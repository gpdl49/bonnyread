package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"

	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

// Exercise the private handoff from a real season worker completion using
// the synthetic Newznab fixture in TestTVSeasonSearchHTTP.
func checkTVPackPreparation(t *testing.T, f *scopeFixture, job *rivertype.JobRow, memberID, tvGroup, indexerID string, member *http.Cookie) {
	t.Helper()
	ctx, app := t.Context(), f.core
	db := app.store.Catalog
	source := db.IndexerSearch.Query().Where(indexersearch.SearchIDEQ(tv.PackSearchKey(job.ID, job.CreatedAt)),
		indexersearch.IndexerIDEQ(indexerID)).OnlyX(ctx)
	if len(source.Releases) != 1 || source.Releases[0].TVPack == nil {
		t.Fatal("only the selected pack should be retained for preparation")
	}
	ref := tv.PackRecommendationRef{JobID: job.ID, SearchCreatedAt: job.CreatedAt, ReleaseID: source.Releases[0].ID}
	principalContext := func(cookie *http.Cookie) context.Context {
		p, err := app.Authenticate(ctx, access.CredentialSession, cookie.Value)
		if err != nil {
			t.Fatal(err)
		}
		return httpapi.WithPrincipal(ctx, p)
	}
	refuse := func(ctx context.Context, ref tv.PackRecommendationRef, want error) {
		t.Helper()
		row, created, err := app.tvSearch().PreparePackGrab(ctx, ref, requestPrincipal(ctx))
		if row != nil || created || err == nil || want != nil && !errors.Is(err, want) {
			t.Fatalf("unexpected refused preparation: created=%t err=%v want=%v", created, err, want)
		}
	}
	refuse(principalContext(f.owner), ref, tv.ErrPackUnavailable)
	refuse(principalContext(member), ref, nil) // Search permission alone cannot reserve.
	manager := f.assign(memberID, `{"role":"manager","kinds":["tv"],"libraryGroupIds":["`+tvGroup+`"]}`, f.owner)
	managerCtx := principalContext(member)
	staleRef := ref
	staleRef.SearchCreatedAt = staleRef.SearchCreatedAt.Add(-time.Second)
	refuse(managerCtx, staleRef, tv.ErrPackUnavailable)

	slot := db.ItemSlot.Query().Order(itemslot.ByID()).FirstX(ctx)
	db.ItemSlot.UpdateOneID(slot.ID).SetMonitored(false).ExecX(ctx)
	refuse(managerCtx, ref, tv.ErrPackStale)
	db.ItemSlot.UpdateOneID(slot.ID).SetMonitored(true).ExecX(ctx)
	placement := db.TitleSlot.GetX(ctx, slot.TitleSlotID)
	db.TitleSlot.UpdateOneID(placement.ID).SetPath("moved").ExecX(ctx)
	refuse(managerCtx, ref, tv.ErrPackStale)
	db.TitleSlot.UpdateOneID(placement.ID).SetPath(placement.Path).ExecX(ctx)
	// A range must still pass every payload episode. A full season would
	// continue with the others (TestSupersessionPackDropsImportingTarget).
	fullSeason := source.Releases[0].TVPack.FullSeason
	if !fullSeason {
		db.TitleSlot.UpdateOneID(placement.ID).SetPackPolicyOverride(map[string]any{"policy": "any"}).ExecX(ctx)
		file := db.CatalogFile.Create().SetTitleSlotID(placement.ID).SetRootFolderID(placement.RootFolderID).
			SetPath("Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Test.mkv").SetSizeBytes(1000000).SaveX(ctx)
		db.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(slot.ID).ExecX(ctx)
		refuse(managerCtx, ref, tv.ErrPackStale)
		db.CatalogFile.DeleteOneID(file.ID).ExecX(ctx)
		db.TitleSlot.UpdateOneID(placement.ID).ClearPackPolicyOverride().ExecX(ctx)
	}

	db.User.UpdateOneID(memberID).SetDisabled(true).ExecX(ctx)
	refuse(managerCtx, ref, tv.ErrPackUnavailable)
	db.User.UpdateOneID(memberID).SetDisabled(false).ExecX(ctx)
	if db.TVPackDownload.Query().CountX(ctx) != 0 || db.Download.Query().CountX(ctx) != 0 || db.DownloadTarget.Query().CountX(ctx) != 0 {
		t.Fatal("a refusal reserved slots")
	}

	// Upgradable files arrived after search. The old recommendation no
	// longer grants a claim, even though the pack still ranks above them.
	lower := db.CatalogFile.Create().SetTitleSlotID(placement.ID).SetRootFolderID(placement.RootFolderID).
		SetPath("Quiet.Harbor.S01E01.720p.WEB-DL.mkv").SetSizeBytes(1000000).SaveX(ctx)
	db.CatalogFileLink.Create().SetFileID(lower.ID).SetItemSlotID(slot.ID).ExecX(ctx)
	refusal, explanation := tvcatalog.ErrTVPackCoveredGain, tvcatalog.ErrTVPackCoveredGain.Error()
	if fullSeason {
		for _, other := range db.ItemSlot.Query().Where(itemslot.IDNEQ(slot.ID)).AllX(ctx) {
			db.CatalogFileLink.Create().SetFileID(lower.ID).SetItemSlotID(other.ID).ExecX(ctx)
		}
		refusal, explanation = tv.ErrPackTargetsChanged, "The season pack offer changed."
	}
	refuse(managerCtx, ref, refusal)
	blockedGrab := "/api/v1/tv/season-searches/" + strconv.FormatInt(job.ID, 10) + "/candidates/" + ref.ReleaseID + "/grab"
	blocked := f.call(http.MethodPost, blockedGrab, "", member)
	f.expect(blocked, http.StatusConflict, "conflict")
	if !strings.Contains(blocked.Body.String(), explanation) {
		t.Fatalf("pack refusal lacked its coverage explanation: %s", blocked.Body)
	}
	db.CatalogFile.DeleteOneID(lower.ID).ExecX(ctx)

	original := source.Releases[0]
	// The grab route (grabTVSeasonPack) reserves the pack and queues its
	// submission; the owner did not request the search, so cannot grab it.
	grab := "/api/v1/tv/season-searches/" + strconv.FormatInt(job.ID, 10) + "/candidates/" + ref.ReleaseID + "/grab"
	f.expect(f.call(http.MethodPost, grab, "", f.owner), http.StatusNotFound, "not_found")
	f.expect(f.call(http.MethodPost, "/api/v1/tv/season-searches/"+strconv.FormatInt(job.ID, 10)+"/candidates/managed:x:y/grab", "", member),
		http.StatusNotFound, "not_found")
	reply := f.call(http.MethodPost, grab, "", member, "Idempotency-Key", "tv-pack-grab")
	f.expect(reply, http.StatusAccepted, "")
	var reserved gen.TVPackReservation
	if err := json.Unmarshal(reply.Body.Bytes(), &reserved); err != nil {
		t.Fatal(err)
	}
	row, err := downloadrow.ReadTVPack(ctx, db, reserved.Id.String())
	if err != nil {
		t.Fatal(err)
	}
	if reserved.Phase != gen.TVPackReservationPhasePrepared || reserved.Version != row.Version || len(reserved.HeldClaims) != len(row.Edges.Targets) {
		t.Fatalf("grab reply %+v does not match the reservation", reserved)
	}
	again := f.call(http.MethodPost, grab, "", member, "Idempotency-Key", "tv-pack-grab")
	f.expect(again, http.StatusAccepted, "")
	var replayed gen.TVPackReservation
	if err := json.Unmarshal(again.Body.Bytes(), &replayed); err != nil {
		t.Fatal(err)
	}
	if again.Header().Get("Idempotent-Replayed") != "true" || replayed.Id != reserved.Id || replayed.Version != reserved.Version {
		t.Fatal("the pack grab did not replay")
	}
	// Another key grabs the same candidate again: same reservation, and the
	// submission job stays unique.
	f.expect(f.call(http.MethodPost, grab, "", member), http.StatusAccepted, "")
	if db.Download.Query().CountX(ctx) != 1 {
		t.Fatal("a repeated pack grab created another Download")
	}
	sourceNotice := wantDownloadNotice(t, db, row.ID, contract.Grabbed, "Season 1", "Episode 1")
	if sourceNotice.Actor.Type != "user" || sourceNotice.OwnerID != memberID {
		t.Fatal("interactive pack grab lost its requester")
	}
	pack := row.Edges.TvPack
	if row.ReleaseID != original.ID || row.ReleaseTitle != original.Title || valueOf(row.ReleaseSizeBytes) != original.SizeBytes ||
		valueOf(row.IndexerID) != indexerID || row.NzbURL != original.NZBURL || pack.FullSeason != original.TVPack.FullSeason ||
		pack.TitleSlotID != placement.ID || pack.RootFolderID != placement.RootFolderID || pack.PlacementPath != placement.Path ||
		row.Phase != download.PhaseSubmitting || row.RootFolderID != nil {
		t.Fatal("reservation differs from selected release or placement")
	}
	// The Download's targets are exactly the offer's gain episodes (D30).
	var gains []int64
	for _, want := range original.TVPack.Targets {
		if want.Gain {
			gains = append(gains, want.ItemSlotID)
		}
	}
	var targets []int64
	for _, target := range row.Edges.Targets {
		targets = append(targets, target.ItemSlotID)
	}
	slices.Sort(gains)
	if !slices.Equal(gains, targets) {
		t.Fatalf("reservation targets %v, want gain slots %v", targets, gains)
	}
	db.IndexerSearch.DeleteOneID(source.ID).ExecX(ctx)
	replay, created, err := app.tvSearch().PreparePackGrab(managerCtx, ref, requestPrincipal(managerCtx))
	if err != nil || created || replay.ID != row.ID || len(replay.Edges.Targets) != len(row.Edges.Targets) {
		t.Fatalf("replay after source removal: created=%t err=%v", created, err)
	}
	f.expect(f.call("DELETE", "/api/v1/users/"+memberID+"/role-assignments/"+manager.ID, "", f.owner), http.StatusNoContent, "")
	refuse(managerCtx, ref, nil) // A stale caller principal cannot override revocation.
	if db.Download.Query().Where(downloadrow.NotTVPack()).ExistX(ctx) || db.CatalogFile.Query().ExistX(ctx) {
		t.Fatal("reservation created an episode download or file")
	}
	var submits int
	if err := app.store.State.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM river_job WHERE args ->> 'action' = '"+workflow.TVSubmitAction+"'").Scan(&submits); err != nil || submits != 0 {
		t.Fatalf("unexpected submit jobs: %d (%v)", submits, err)
	}
	packJobs, err := app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds((tv.PackArgs{}).Kind()))
	if err != nil || len(packJobs.Jobs) != 1 {
		t.Fatalf("the pack grab queued %v submission jobs (%v)", packJobs, err)
	}
}
