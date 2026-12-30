package app

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

func TestTVPackReservationStatusHTTP(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, _ := newTVPackWorkerFixture(t, database)
		web := f.http()
		ctx, s := t.Context(), f.app.store
		db := s.Catalog
		const route = "/api/v1/tv/pack-reservations"
		const privateDetail = "private worker failure at https://synthetic.invalid/?token=secret"
		pack := f.pack.Edges.TvPack
		setPhase := func(phase download.Phase, detail string) {
			t.Helper()
			// Raw writes seed phases that DLD-042 would not reach from here.
			_, err := s.State.DB.ExecContext(ctx, store.Bind(s.IsPostgres(), "UPDATE downloads SET phase = ?, detail = ? WHERE id = ?"),
				string(phase), detail, f.pack.ID)
			f.must(err)
		}
		db.Download.UpdateOneID(f.pack.ID).SetPhase(download.PhaseDuplicateHeld).
			SetAddIntent(true).SetClientID("client-private").SetHeldClientID("duplicate-private").
			SetDetail("external_or_unresolved_original").ExecX(ctx)

		otherRoot := uuid.NewString()
		db.RootFolder.Create().SetID(otherRoot).SetPath(filepath.Join(t.TempDir(), "other-tv")).
			SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).ExecX(ctx)
		// A terminal row can keep its historical root after the placement moves.
		completedID := "00000000-0000-4000-8000-000000000001"
		db.Download.Create().SetID(completedID).SetPhase(download.PhaseImported).SetReleaseID("private-completed-release").
			SetIndexerID(valueOf(f.pack.IndexerID)).SetReleaseTitle("private-completed-title").SetReleaseSizeBytes(1).
			SetNzbURL("https://synthetic.invalid/private-completed-nzb").SetDetail(privateDetail).ExecX(ctx)
		db.TVPackDownload.Create().SetDownloadID(completedID).
			SetSearchJobID(98989).SetNillableSearchCreatedAt(pack.SearchCreatedAt).SetNillableRequesterID(pack.RequesterID).
			SetTitleSlotID(pack.TitleSlotID).SetSeasonID(pack.SeasonID).SetRootFolderID(otherRoot).
			SetPlacementPath("private-historical-placement").SetReleaseID("private-completed-release").
			SetFullSeason(true).ExecX(ctx)

		group := func(name, root string) string {
			t.Helper()
			w := web.call(http.MethodPost, "/api/v1/library-groups",
				fmt.Sprintf(`{"name":%q,"rootFolderIds":[%q]}`, name, root), web.owner)
			web.expect(w, http.StatusCreated, "")
			return decode[struct{ ID string }](t, w).ID
		}
		firstGroup := group("First", pack.RootFolderID)
		otherGroup := group("Other", otherRoot)
		viewerAssignment := func(kind, group string) string {
			return fmt.Sprintf(`{"role":"viewer","kinds":[%q],"libraryGroupIds":[%q]}`, kind, group)
		}
		readerID, reader := web.scopedUser("pack-reader", viewerAssignment("tv", firstGroup))
		_, other := web.scopedUser("pack-other", viewerAssignment("tv", otherGroup))
		_, movies := web.scopedUser("pack-movies", viewerAssignment("movie", firstGroup))
		_, requester := web.scopedUser("pack-requester", `{"role":"requester"}`)

		web.expect(web.call(http.MethodGet, route, "", nil), http.StatusUnauthorized, "unauthenticated")
		web.expect(web.call(http.MethodGet, route, "", requester), http.StatusForbidden, "forbidden")
		web.expect(web.call(http.MethodGet, route+"?cursor=bogus", "", web.owner), http.StatusBadRequest, "cursor_mismatch")
		foreignCursor := base64.RawURLEncoding.EncodeToString([]byte("tv-downloads\x00" + f.pack.ID))
		web.expect(web.call(http.MethodGet, route+"?cursor="+foreignCursor, "", web.owner), http.StatusBadRequest, "cursor_mismatch")
		web.expect(web.call(http.MethodPost, route, "", web.owner), http.StatusMethodNotAllowed, "")

		read := func(path string, cookie *http.Cookie, headers ...string) gen.TVPackReservationPage {
			t.Helper()
			w := web.call(http.MethodGet, path, "", cookie, headers...)
			web.expect(w, http.StatusOK, "")
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("pack status is cacheable")
			}
			for _, secret := range []string{
				f.pack.NzbURL, f.pack.ReleaseID, f.pack.ReleaseTitle, valueOf(pack.RequesterID),
				valueOf(f.pack.IndexerID), pack.PlacementPath, "synthetic.invalid", "private-completed",
				"private-historical-placement", "client-private", "duplicate-private", "private-journal",
				"searchJobId", "offerSnapshot", "sourcePath", "sha256", "addIntent",
			} {
				if strings.Contains(w.Body.String(), secret) {
					t.Fatalf("private reservation data exposed: %q", secret)
				}
			}
			var page gen.TVPackReservationPage
			decoder := json.NewDecoder(w.Body)
			decoder.DisallowUnknownFields()
			f.must(decoder.Decode(&page))
			return page
		}
		only := func(page gen.TVPackReservationPage, id string) gen.TVPackReservation {
			t.Helper()
			if len(page.Items) != 1 || page.Items[0].Id.String() != id {
				t.Fatalf("unexpected reservation page: %+v", page)
			}
			return page.Items[0]
		}
		assertEmpty := func(page gen.TVPackReservationPage) {
			t.Helper()
			if page.Items == nil || len(page.Items) != 0 || !page.NextCursor.IsNull() {
				t.Fatalf("expected an empty page, got %+v", page)
			}
		}

		ownerPage := read(route+"?limit=1", web.owner)
		terminal := only(ownerPage, completedID)
		if string(terminal.Phase) != "imported" || terminal.HeldClaims == nil || len(terminal.HeldClaims) != 0 ||
			terminal.RecoveryReason != nil {
			t.Fatalf("unexpected terminal status: %+v", terminal)
		}
		cursor, err := ownerPage.NextCursor.Get()
		f.must(err)
		next := route + "?limit=1&cursor=" + url.QueryEscape(cursor)
		only(read(next, web.owner), f.pack.ID)
		only(read(next, reader), f.pack.ID)
		assertEmpty(read(next, other))

		scoped := read(route+"?limit=1", reader)
		held := only(scoped, f.pack.ID)
		if !scoped.NextCursor.IsNull() || held.Id.String() != f.pack.ID || string(held.Phase) != "duplicate_held" ||
			held.RecoveryReason == nil || *held.RecoveryReason != "external_or_unresolved_original" ||
			// Only the gain episode is a held claim; the already-satisfied
			// episode 1 is not (D30).
			!held.FullSeason || len(held.HeldClaims) != 1 || held.HeldClaims[0].Episode != 2 || !held.HeldClaims[0].Gain ||
			held.HeldClaims[0].ItemSlotId != strconv.FormatInt(pack.OfferSnapshot.Targets[1].ItemSlotID, 10) ||
			// Episode 1 is shown as covered by the pack instead.
			held.CoveredEpisodes == nil || !slices.Equal(*held.CoveredEpisodes, []int{1}) {
			t.Fatalf("unexpected held status: %+v", held)
		}
		only(read(route, other), completedID)
		assertEmpty(read(route, movies))
		for _, permission := range []string{"activity:read", "library:read"} {
			w := web.call(http.MethodPost, "/api/v1/api-keys",
				fmt.Sprintf(`{"name":"pack-cap","permissions":[%q]}`, permission), web.owner)
			web.expect(w, http.StatusCreated, "")
			key := decode[struct{ Secret string }](t, w).Secret
			if permission == "activity:read" {
				assertEmpty(read(route, nil, "X-Api-Key", key))
			} else {
				web.expect(web.call(http.MethodGet, route, "", nil, "X-Api-Key", key), http.StatusForbidden, "forbidden")
			}
		}

		reason := func(want gen.TVPackRecoveryReason) {
			t.Helper()
			row := only(read(route, reader), f.pack.ID)
			// Claims are compared by slot: without an offer snapshot the view
			// cannot name their episodes.
			slots := func(claims []gen.TVPackHeldClaim) []string {
				var ids []string
				for _, claim := range claims {
					ids = append(ids, claim.ItemSlotId)
				}
				return ids
			}
			if row.RecoveryReason == nil || *row.RecoveryReason != want || !slices.Equal(slots(row.HeldClaims), slots(held.HeldClaims)) {
				t.Fatalf("want %s and unchanged claims, got %+v", want, row)
			}
		}
		setPhase(download.PhaseSubmissionUnknown, privateDetail)
		reason("submission_unconfirmed")
		setPhase(download.PhaseSubmissionUnknown, "marker_absent")
		reason("marker_absent")

		setPhase(download.PhaseImporting, "history_settled")
		reason("awaiting_import")
		op := db.TVPackPlacement.Create().SetID(uuid.New()).SetDownloadID(f.pack.ID).SetOrdinal(0).
			SetRootMarker(uuid.New()).SetSourcePath("private-journal-source").SetLibraryPath("private-journal-destination").
			SetSha256("private-journal-hash").SetSizeBytes(1).SetItemSlotIds([]int64{f.slot.ID}).SaveX(ctx)
		reason("import_placement_pending")
		op.Update().SetFileID(db.CatalogFile.Query().OnlyIDX(ctx)).ExecX(ctx)
		reason("import_cleanup_pending")
		op.Update().SetCleaned(true).ExecX(ctx)
		reason("import_completion_pending")

		_, err = s.State.DB.ExecContext(ctx, store.Bind(s.IsPostgres(), "UPDATE tv_pack_downloads SET offer_snapshot = NULL WHERE download_id = ?"), f.pack.ID)
		f.must(err)
		reason("offer_snapshot_unavailable")

		db.TitleSlot.UpdateOneID(pack.TitleSlotID).SetRootFolderID(otherRoot).ExecX(ctx)
		reason("placement_changed")
		only(read(route, other), completedID)
		_, err = s.State.DB.ExecContext(ctx, store.Bind(s.IsPostgres(), "UPDATE downloads SET nzb_url = '' WHERE id = ?"), f.pack.ID)
		f.must(err)
		reason("release_url_unavailable")

		assignment := web.assign(readerID, viewerAssignment("tv", otherGroup), web.owner)
		allAssignments := decode[struct{ Items []assignmentReply }](t,
			web.call(http.MethodGet, "/api/v1/users/"+readerID+"/role-assignments", "", web.owner)).Items
		for _, a := range allAssignments {
			if a.ID != assignment.ID {
				web.expect(web.call(http.MethodDelete, "/api/v1/users/"+readerID+"/role-assignments/"+a.ID, "", web.owner),
					http.StatusNoContent, "")
			}
		}
		only(read(route, reader), completedID)
		assertEmpty(read(next, reader))

		var jobs int
		f.must(s.State.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM river_job WHERE kind IN ('tv_pack_submission', 'tv_pack_import')").Scan(&jobs))
		if jobs != 0 || db.Download.Query().Where(downloadrow.NotTVPack()).ExistX(ctx) || pendingPackClaims(ctx, db) != 1 ||
			db.Download.GetX(ctx, f.pack.ID).Version != f.pack.Version {
			t.Fatal("status changed pack state or scheduled pack work")
		}
	})
}
