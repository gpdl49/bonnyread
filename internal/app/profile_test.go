package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/fixture"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/search"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// rankedItem is a listed search result with its evaluation.
type rankedItem struct {
	ID         string
	Accepted   bool
	Reasons    []string
	Evaluation struct {
		Rank     int
		Quality  string
		Score    int
		LostTo   *struct{ ReleaseID, Key string }
		Findings []struct{ Stage, Code, Outcome string }
	}
}

// profileItemsJSON lists items worst first; allowed qualities are named.
func profileItemsJSON(allowed ...string) string {
	var items []string
	for _, q := range []string{"HDTV-720p", "WEBDL-720p", "HDTV-1080p", "WEBDL-1080p", "Bluray-1080p", "Remux-1080p"} {
		items = append(items, fmt.Sprintf(`{"name":%q,"qualities":[%q],"allowed":%t}`, q, q, slices.Contains(allowed, q)))
	}
	return "[" + strings.Join(items, ",") + "]"
}

func TestProfileCRUDOverHTTP(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := cookieCredential(h.login())

	w := h.send("GET", "/api/v1/qualities", "", owner)
	h.expect(w, 200, "")
	if !strings.Contains(w.Body.String(), `"id":"WEBDL-1080p"`) {
		t.Fatalf("catalogue: %s", w.Body)
	}
	profiles := decode[gen.QualityProfiles](t, h.send("GET", "/api/v1/quality-profiles", "", owner))
	if len(profiles.Items) != 1 || profiles.Items[0].Name != "Bonnyread fixture 1080p" || !slices.Equal(profiles.Items[0].Slots, []string{"1080p"}) {
		t.Fatalf("seeded profiles: %+v", profiles)
	}
	seeded := profiles.Items[0].Id

	h.expect(h.send("POST", "/api/v1/custom-formats",
		`{"name":"Broken","includeInRename":false,"conditions":[{"name":"bad","type":"release_title","negate":false,"required":true,"patterns":["("]}]}`, owner),
		422, "invalid_custom_format")
	w = h.send("POST", "/api/v1/custom-formats",
		`{"name":"x265","includeInRename":false,"conditions":[{"name":"x265","type":"release_title","negate":false,"required":true,"patterns":["\\bx265\\b"]}]}`, owner)
	h.expect(w, 201, "")
	format := decode[gen.CustomFormat](t, w)

	body := func(name, cutoff string, allowed ...string) string {
		return fmt.Sprintf(`{"name":%q,"items":%s,"cutoff":%q,"upgradesAllowed":true,"minFormatScore":0,"upgradeUntilScore":0,
			"upgradeScoreIncrement":1,"formatScores":[{"formatId":%d,"score":-100}]}`, name, profileItemsJSON(allowed...), cutoff, format.Id)
	}
	h.expect(h.send("POST", "/api/v1/quality-profiles", body("Bad cutoff", "Remux-1080p", "WEBDL-1080p"), owner), 422, "invalid_profile")
	h.expect(h.send("POST", "/api/v1/quality-profiles",
		`{"name":"Unknown","items":[{"name":"Nope","qualities":["Nope"],"allowed":true}],"cutoff":"Nope","upgradesAllowed":true,"minFormatScore":0,"upgradeUntilScore":0,"upgradeScoreIncrement":1,"formatScores":[]}`, owner),
		422, "invalid_profile")
	w = h.send("POST", "/api/v1/quality-profiles", body("Lantern 1080p", "Bluray-1080p", "WEBDL-1080p", "Bluray-1080p"), owner)
	h.expect(w, 201, "")
	created := decode[gen.QualityProfile](t, w)
	if w.Header().Get("ETag") != `"1"` || len(created.FormatScores) != 1 || created.FormatScores[0].Score != -100 {
		t.Fatalf("created %+v etag %q", created, w.Header().Get("ETag"))
	}
	h.expect(h.send("POST", "/api/v1/quality-profiles", body("Lantern 1080p", "Bluray-1080p", "Bluray-1080p"), owner), 409, "conflict")

	route := fmt.Sprintf("/api/v1/quality-profiles/%d", created.Id)
	replace := func(etag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("PUT", route, strings.NewReader(body("Lantern 1080p", "WEBDL-1080p", "WEBDL-1080p", "Bluray-1080p")))
		r.RemoteAddr = "127.0.0.1:50000"
		r.Header.Set("Origin", identityOrigin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("If-Match", etag)
		r.AddCookie(owner.cookie)
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, r)
		return rec
	}
	h.expect(replace(`"7"`), 412, "precondition_failed")
	w = replace(`"1"`)
	h.expect(w, 200, "")
	if updated := decode[gen.QualityProfile](t, w); updated.Version != 2 || updated.Cutoff != "WEBDL-1080p" {
		t.Fatalf("replaced %+v", updated)
	}

	h.expect(h.send("PUT", "/api/v1/slot-profiles/1080p", fmt.Sprintf(`{"profileId":%d}`, created.Id), owner), 200, "")
	links := decode[gen.SlotProfiles](t, h.send("GET", "/api/v1/slot-profiles", "", owner))
	if len(links.Items) != 1 || links.Items[0].ProfileId != created.Id {
		t.Fatalf("links %+v", links)
	}
	remove := func(route, etag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("DELETE", route, nil)
		r.RemoteAddr = "127.0.0.1:50000"
		r.Header.Set("Origin", identityOrigin)
		r.Header.Set("If-Match", etag)
		r.AddCookie(owner.cookie)
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, r)
		return rec
	}
	h.expect(remove(route, `"2"`), 409, "profile_in_use")
	h.expect(remove(fmt.Sprintf("/api/v1/quality-profiles/%d", seeded), `"1"`), 204, "")
	if events := h.audit("quality_profile.deleted"); len(events) != 1 {
		t.Fatalf("delete audit rows: %d", len(events))
	}

	// Viewers hold activity:read but not profile:read (10-security).
	h.addUser("profile-viewer", user.RoleViewer)
	viewer := cookieCredential(h.loginAs("profile-viewer"))
	h.expect(h.send("GET", "/api/v1/quality-profiles", "", viewer), 403, "")
	h.expect(h.send("PUT", "/api/v1/slot-profiles/1080p", fmt.Sprintf(`{"profileId":%d}`, created.Id), viewer), 403, "")
	h.expect(h.send("GET", "/api/v1/blocklist", "", viewer), 200, "")
}

func TestSearchRankingExplanationAndBlocklistGate(t *testing.T) {
	h := openIdentityApp(t, nil)
	core := h.core
	ctx := t.Context()
	login, err := core.Login(ctx, "fixture-owner", identityPassword)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := core.Authenticate(ctx, access.CredentialSession, login.Token)
	if err != nil {
		t.Fatal(err)
	}
	ctx = httpapi.WithPrincipal(ctx, principal)

	format, err := core.CreateCustomFormat(ctx, gen.CustomFormatInput{Name: "x265", Conditions: []gen.CustomFormatCondition{
		{Name: "x265", Type: gen.CustomFormatConditionTypeReleaseTitle, Required: true, Patterns: &[]string{`\bx265\b`}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var items []gen.QualityProfileItem
	if err := json.Unmarshal([]byte(profileItemsJSON("WEBDL-1080p", "Bluray-1080p")), &items); err != nil {
		t.Fatal(err)
	}
	profile, err := core.CreateQualityProfile(ctx, gen.QualityProfileInput{Name: "Ranked", Items: items, Cutoff: "Bluray-1080p",
		UpgradesAllowed: true, UpgradeScoreIncrement: 1, FormatScores: []gen.FormatScore{{FormatId: format.Id, Score: -100}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.ReplaceSlotProfile(ctx, "1080p", gen.SlotProfileInput{ProfileId: profile.Id}); err != nil {
		t.Fatal(err)
	}
	runtime := 120
	movie := newTestMovie(t, core.store, moviecatalog.MovieInput{Title: "Lantern Harbor", Year: 2024, Slot: "1080p", RuntimeMinutes: &runtime})
	eval, err := moviework.LoadEvaluation(ctx, arr.Engine{}, core.store.Catalog, testMovie(t, core.store.Catalog, movie.ID), evaluate.Interactive)
	if err != nil {
		t.Fatal(err)
	}
	published := time.Now().Add(-48 * time.Hour)
	fixtureRelease := func(guid, title string) acquisition.Release {
		return acquisition.Release{GUID: guid, Key: guid, Title: title, Size: 8 << 30, PublishedAt: published, Download: "http://fixture.invalid/get/" + guid}
	}
	var releases []model.Release
	for _, r := range []acquisition.Release{
		fixtureRelease("web", "Lantern.Harbor.2024.1080p.WEB-DL.H264-Group"),
		fixtureRelease("sd", "Lantern.Harbor.2024.720p.WEB-DL.H264-Group"),
		fixtureRelease("bluray", "Lantern.Harbor.2024.1080p.BluRay.x264-Group"),
		fixtureRelease("hevc", "Lantern.Harbor.2024.1080p.WEB-DL.x265-Group"),
		fixtureRelease("other", "Another.Movie.2024.1080p.BluRay.x264-Group"),
	} {
		releases = append(releases, eval.SearchVerdict(ctx, r.GUID, IndexerID, r))
	}
	if err := core.store.Catalog.Search.Create().SetID("ranked-search").SetItemID(movie.ID).SetState(search.StateSucceeded).
		SetReleases(releases).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	list := func() []rankedItem {
		t.Helper()
		reply, err := core.Execute(ctx, httpapi.Call{Operation: "listSearchResults", SearchID: "ranked-search"})
		if err != nil || reply.Status != 200 {
			t.Fatalf("list: %d %s %v", reply.Status, reply.Body, err)
		}
		var page struct{ Items []rankedItem }
		if err := json.Unmarshal(reply.Body, &page); err != nil {
			t.Fatal(err)
		}
		return page.Items
	}
	items2 := list()
	var order []string
	for _, item := range items2 {
		order = append(order, item.ID)
	}
	if !slices.Equal(order, []string{"bluray", "web", "sd", "hevc", "other"}) {
		t.Fatalf("order %v", order)
	}
	winner, runnerUp := items2[0], items2[1]
	if winner.Evaluation.Rank != 1 || winner.Evaluation.LostTo != nil || !slices.Equal(winner.Reasons, []string{"Fill"}) ||
		winner.Evaluation.Quality != "Bluray-1080p" {
		t.Fatalf("winner %+v", winner)
	}
	if runnerUp.Evaluation.Rank != 2 || runnerUp.Evaluation.LostTo == nil || runnerUp.Evaluation.LostTo.ReleaseID != "bluray" ||
		runnerUp.Evaluation.LostTo.Key != "quality" {
		t.Fatalf("runner-up %+v", runnerUp)
	}
	// Explain mode records the passing checks too (EVL-098).
	if !slices.ContainsFunc(runnerUp.Evaluation.Findings, func(f struct{ Stage, Code, Outcome string }) bool {
		return f.Code == "QualityNotAllowed" && f.Outcome == "pass"
	}) {
		t.Fatalf("runner-up findings lack the quality pass: %+v", runnerUp.Evaluation.Findings)
	}
	for id, code := range map[string]string{"sd": "QualityNotAllowed", "hevc": "CFBelowMinimum", "other": "SearchMismatch"} {
		i := slices.IndexFunc(items2, func(item rankedItem) bool {
			return item.ID == id
		})
		if items2[i].Accepted || !slices.Contains(items2[i].Reasons, code) || items2[i].Evaluation.Rank != 0 {
			t.Fatalf("%s: %+v", id, items2[i])
		}
	}

	// A failed grab of the winner blocklists it; the grab gate and the next
	// evaluation both reject it (EVL-058).
	row, err := core.store.Catalog.Download.Create().SetID("failed-download").SetReleaseID("bluray").
		SetReleaseTitle("Lantern.Harbor.2024.1080p.BluRay.x264-Group").SetNzbURL("http://fixture.invalid/get/bluray").SetPhase(download.PhaseFailed).Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := core.store.Transact(ctx, func(tx *store.Tx) error { return targetMovieID(ctx, tx, row.ID, movie.ID) }); err != nil {
		t.Fatal(err)
	}
	if err := core.store.Transact(ctx, func(tx *store.Tx) error { return downloads.BlocklistDownload(ctx, tx, row, "add_rejected") }); err != nil {
		t.Fatal(err)
	}
	if err := core.store.Transact(ctx, func(tx *store.Tx) error { return downloads.BlocklistDownload(ctx, tx, row, "add_rejected") }); err != nil {
		t.Fatal(err)
	}
	wantItem := movie.APIID()
	page, err := core.ListBlocklist(ctx, gen.ListBlocklistParams{})
	if err != nil || len(page.Items) != 1 || page.Items[0].ReleaseKey != "bluray" || *page.Items[0].IndexerId != IndexerID ||
		page.Items[0].Reason != "add_rejected" || page.Items[0].ItemId == nil || *page.Items[0].ItemId != wantItem {
		t.Fatalf("blocklist %+v %v", page, err)
	}
	if err := core.store.Catalog.Download.DeleteOneID(row.ID).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	reply, err := core.Execute(ctx, httpapi.Call{Operation: "grabRelease", SearchID: "ranked-search", ResultID: "bluray",
		IdempotencyKey: "grab-blocked", RequestHash: "grab-blocked"})
	if problem := new(httpapi.Problem); !errors.As(err, &problem) || problem.Code != "release_blocklisted" {
		t.Fatalf("grab of a blocklisted release: %d %s %v", reply.Status, reply.Body, err)
	}
	eval, err = moviework.LoadEvaluation(ctx, arr.Engine{}, core.store.Catalog, testMovie(t, core.store.Catalog, movie.ID), evaluate.Interactive)
	if err != nil {
		t.Fatal(err)
	}
	again := eval.SearchVerdict(ctx, "bluray", IndexerID, fixtureRelease("bluray", "Lantern.Harbor.2024.1080p.BluRay.x264-Group"))
	if again.Accepted || !slices.Contains(again.Reasons, "Blocklisted") {
		t.Fatalf("blocklisted release re-evaluated as %+v", again)
	}
	if err := core.DeleteBlocklistEntry(ctx, page.Items[0].Id); err != nil {
		t.Fatal(err)
	}
	if page, err := core.ListBlocklist(ctx, gen.ListBlocklistParams{}); err != nil || len(page.Items) != 0 {
		t.Fatalf("entry not removed: %+v %v", page, err)
	}
}

func TestMissingSlotProfileRejectsEveryRelease(t *testing.T) {
	h := openIdentityApp(t, nil)
	ctx := t.Context()
	movie := newTestMovie(t, h.core.store, moviecatalog.MovieInput{Title: "Lantern Harbor", Year: 2024, Slot: "2160p"})
	// A movie always has a TitleSlot profile; bind it to one that does not exist.
	h.core.store.Catalog.TitleSlot.UpdateOneID(movie.TitleSlotID).SetQualityProfileID(999999).ExecX(ctx)
	eval, err := moviework.LoadEvaluation(ctx, arr.Engine{}, h.core.store.Catalog, movie, evaluate.Interactive)
	if err != nil {
		t.Fatal(err)
	}
	verdict := eval.SearchVerdict(ctx, "x", IndexerID, acquisition.Release{GUID: "x", Title: fixture.AcceptedTitle, Download: "http://fixture.invalid/get/x"})
	if verdict.Accepted || !slices.Equal(verdict.Reasons, []string{evaluation.ProfileMissing}) {
		t.Fatalf("verdict %+v", verdict)
	}
}

// rejectingDownloader refuses every add, as a client rejecting a bad NZB.
type rejectingDownloader struct{}

func (rejectingDownloader) Verify(context.Context, string) error { return nil }
func (rejectingDownloader) Add(context.Context, string, []byte) (nzbfast.AddReceipt, error) {
	return nzbfast.AddReceipt{}, nzbfast.ErrRejected
}
func (rejectingDownloader) Observe(context.Context, string, string) (nzbfast.Observation, error) {
	return nzbfast.Observation{Phase: "submission_unknown", Detail: "marker_absent"}, nil
}

func TestFailedGrabBlocklistsTheFixtureRelease(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	server := httptest.NewUnstartedServer(nil)
	base := &url.URL{Scheme: "http", Host: server.Listener.Addr().String()}
	server.Config.Handler = fixture.HTTP(base, "fixture-indexer-key")
	server.Start()
	defer server.Close()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"download", "library"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "owner"), []byte(identityPassword), 0600); err != nil {
		t.Fatal(err)
	}
	core, err := Open(ctx, Config{
		StateDir: filepath.Join(root, "state"), DownloadDir: filepath.Join(root, "download"), LibraryDir: filepath.Join(root, "library"),
		IndexerOrigin: base.String(), IndexerKey: "fixture-indexer-key", NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader-key",
		OwnerName: "fixture-owner", OwnerPasswordFile: filepath.Join(root, "owner"),
	})
	if err != nil {
		t.Fatal(err)
	}
	core.downloader = rejectingDownloader{}
	if err := core.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = core.Stop(context.Background())
		_ = core.Close()
	}()
	login, err := core.Login(ctx, "fixture-owner", identityPassword)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := core.Authenticate(ctx, access.CredentialSession, login.Token)
	if err != nil {
		t.Fatal(err)
	}
	ctx = httpapi.WithPrincipal(ctx, principal)
	exec := func(call httpapi.Call, status int) httpapi.Reply {
		t.Helper()
		call.RequestHash = call.Operation + call.IdempotencyKey
		reply, err := core.Execute(ctx, call)
		if err != nil || reply.Status != status {
			t.Fatalf("%s: %d %s %v", call.Operation, reply.Status, reply.Body, err)
		}
		return reply
	}
	var movie struct{ ID string }
	if err := json.Unmarshal(exec(httpapi.Call{Operation: "monitorMovie", MetadataID: "fixture:lantern-harbor"}, 201).Body, &movie); err != nil {
		t.Fatal(err)
	}
	searchOnce := func(key string) []model.Release {
		t.Helper()
		var created struct{ SearchID string }
		if err := json.Unmarshal(exec(httpapi.Call{Operation: "createSearch", ItemID: movie.ID, IdempotencyKey: key}, 202).Body, &created); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, ctx, func() bool {
			row, err := core.store.Catalog.Search.Get(ctx, created.SearchID)
			return err == nil && row.State == search.StateSucceeded
		})
		row, err := core.store.Catalog.Search.Get(ctx, created.SearchID)
		if err != nil {
			t.Fatal(err)
		}
		if key == "search-1" {
			exec(httpapi.Call{Operation: "grabRelease", SearchID: created.SearchID, ResultID: fixture.AcceptedGUID, IdempotencyKey: "grab-1"}, 202)
		}
		return row.Releases
	}
	first := searchOnce("search-1")
	if i := slices.IndexFunc(first, func(r model.Release) bool { return r.ID == fixture.AcceptedGUID }); i < 0 || !first[i].Accepted {
		t.Fatalf("first search: %+v", first)
	}
	waitUntil(t, ctx, func() bool {
		count, err := core.store.Catalog.Blocklist.Query().Count(ctx)
		return err == nil && count == 1
	})
	entry, err := core.store.Catalog.Blocklist.Query().Only(ctx)
	if err != nil || entry.IndexerID != IndexerID || entry.ReleaseKey != fixture.AcceptedGUID || entry.Reason != "add_rejected" {
		t.Fatalf("blocklist entry %+v %v", entry, err)
	}
	second := searchOnce("search-2")
	i := slices.IndexFunc(second, func(r model.Release) bool { return r.ID == fixture.AcceptedGUID })
	if i < 0 || second[i].Accepted || !slices.Contains(second[i].Reasons, "Blocklisted") {
		t.Fatalf("second search: %+v", second)
	}
	// A failed Download is not an in-flight holder, so the release would
	// otherwise be a Fill again.
	if failed, err := core.store.Catalog.Download.Query().Where(download.PhaseEQ(download.PhaseFailed)).Count(ctx); err != nil || failed != 1 {
		t.Fatalf("failed downloads %d %v", failed, err)
	}
}
