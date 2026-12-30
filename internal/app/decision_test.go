package app

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/fixture"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestGrabSpaceAndDecisionHistory(t *testing.T) {
	h := openIdentityApp(t, nil)
	ctx := t.Context()
	login, err := h.core.Login(ctx, h.config.OwnerName, identityPassword)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := h.core.Authenticate(ctx, access.CredentialSession, login.Token)
	if err != nil {
		t.Fatal(err)
	}
	owner := cookieCredential(h.login())
	ctx = httpapi.WithPrincipal(ctx, principal)

	const settings = "/api/v1/free-space"
	h.expect(h.send("PUT", settings, `{"minimumFreeBytes":20}`, owner), 200, "")
	if got := decode[gen.FreeSpaceSettings](t, h.send("GET", settings, "", owner)); got.MinimumFreeBytes != 20 {
		t.Fatalf("settings %+v", got)
	}

	runtime := 120
	movie := newTestMovie(t, h.core.store, moviecatalog.MovieInput{Title: fixture.MovieTitle, Year: fixture.MovieYear, RuntimeMinutes: &runtime})
	selected := model.Release{ID: fixture.AcceptedGUID, Title: fixture.AcceptedTitle, SizeBytes: 100,
		NZBURL: "http://fixture.invalid/get/synthetic", Protocol: model.ProtocolUsenet, Accepted: true, Matched: true}
	const search = "synthetic-free-space-search"
	if err := h.core.store.Catalog.Search.Create().SetID(search).SetItemID(movie.ID).SetState("succeeded").SetReleases([]model.Release{selected}).Exec(ctx); err != nil {
		t.Fatal(err)
	}

	daemon := &spaceTestDownloader{downloader: h.core.downloader, bytes: 119}
	h.core.downloader = daemon
	grab := httpapi.Call{Operation: "grabRelease", SearchID: search, ResultID: selected.ID, IdempotencyKey: "space-test", RequestHash: "synthetic-space-test-hash"}
	_, err = h.core.Execute(ctx, grab)
	var p *httpapi.Problem
	if !errors.As(err, &p) || p.Code != "minimum_free_space" {
		t.Fatalf("grab error: %v", err)
	}
	if count := h.core.store.Catalog.Download.Query().CountX(ctx); count != 0 {
		t.Fatalf("refused grab reserved %d downloads", count)
	}
	daemon.bytes++
	reply, err := h.core.Execute(ctx, grab)
	if err != nil || reply.Status != http.StatusAccepted {
		t.Fatalf("grab at exact capacity: %+v %v", reply, err)
	}
	reply, err = h.core.Execute(ctx, grab)
	if err != nil || !reply.Replayed {
		t.Fatalf("grab replay: %+v %v", reply, err)
	}

	route := fmt.Sprintf("/api/v1/items/%d/release-decisions", movie.ID)
	w := h.send("GET", route+"?limit=1", "", owner)
	h.expect(w, 200, "")
	page := decode[gen.ReleaseDecisionPage](t, w)
	cursor, err := page.NextCursor.Get()
	if len(page.Items) != 1 || page.Items[0].Verdict != "grabbed" || page.Items[0].DownloadId == nil || err != nil {
		t.Fatalf("grabbed decision page %+v err=%v", page, err)
	}
	w = h.send("GET", route+"?limit=1&cursor="+cursor, "", owner)
	h.expect(w, 200, "")
	page = decode[gen.ReleaseDecisionPage](t, w)
	if len(page.Items) != 1 || page.Items[0].Verdict != "reject" || !slices.Contains(page.Items[0].Codes, "FreeSpace") || !page.NextCursor.IsNull() {
		t.Fatalf("refused decision page %+v", page)
	}
	unauthorized := httpapi.WithPrincipal(t.Context(), access.Principal{})
	if _, err := h.core.ListReleaseDecisions(unauthorized, movie.APIID(), gen.ListReleaseDecisionsParams{}); err == nil {
		t.Fatal("decision list disclosed an item outside the principal's scope")
	}
}

func TestQualitySizeSettingsOverHTTP(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := cookieCredential(h.login())
	const path = "/api/v1/quality-sizes"
	sizes := decode[gen.QualitySizes](t, h.send("GET", path, "", owner))
	if len(sizes.Items) == 0 {
		t.Fatal("default sizes are missing")
	}
	h.expect(h.send("PUT", path+"/WEBDL-1080p",
		`{"minMbPerMinute":5,"preferredMbPerMinute":2,"maxMbPerMinute":10}`, owner), 422, "invalid_quality_size")
	w := h.send("PUT", path+"/WEBDL-1080p", `{"minMbPerMinute":1.5,"preferredMbPerMinute":6,"maxMbPerMinute":null}`, owner)
	h.expect(w, 200, "")
	saved := decode[gen.QualitySize](t, w)
	if saved.MinMbPerMinute != 1.5 || saved.PreferredMbPerMinute != 6 || !saved.MaxMbPerMinute.IsNull() {
		t.Fatalf("saved size %+v", saved)
	}
	defs, err := profiles.MovieSizeDefinitions(t.Context(), h.core.store.Catalog)
	if d := defs["WEBDL-1080p"]; err != nil || d.Max != nil || d.Min != 1.5 || d.Preferred != 6 {
		t.Fatalf("effective size %+v err=%v", d, err)
	}
}

func TestBlocklistExpiryAndDecisionPruning(t *testing.T) {
	app := openIndexerTestApp(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	movie := newTestMovie(t, app.store, moviecatalog.MovieInput{Title: "Prune Harbor", Year: 2024})
	expires := evaluation.BlocklistExpiration(blocklist.ProtocolTorrent, true, "no_progress", now.AddDate(0, 0, -30))
	if expires == nil || !expires.Equal(now) || evaluation.BlocklistExpiration(blocklist.ProtocolTorrent, false, "no_progress", now) != nil ||
		evaluation.BlocklistExpiration(blocklist.ProtocolUsenet, true, "no_progress", now) != nil ||
		evaluation.BlocklistExpiration(blocklist.ProtocolTorrent, true, "add_rejected", now) != nil {
		t.Fatalf("DLD-091 expiry: %v", expires)
	}
	for _, row := range []struct {
		key     string
		expires *time.Time
	}{{"expired", expires}, {"permanent", nil}, {"active", evaluation.BlocklistExpiration(blocklist.ProtocolTorrent, true, "no_progress", now)}} {
		if err := app.store.Catalog.Blocklist.Create().SetProtocol(blocklist.ProtocolTorrent).SetIndexerID("synthetic").
			SetReleaseKey(row.key).SetTitle("Synthetic").SetReason("no_progress").SetNillableExpiresAt(row.expires).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	index, err := downloads.LoadBlocklist(ctx, app.store.Catalog, now)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]bool{"expired": false, "permanent": true, "active": true} {
		if _, got := index.Lookup(evaluate.Release{ID: key, IndexerID: "synthetic"}); got != want {
			t.Errorf("blocklist lookup for %s = %t, want %t", key, got, want)
		}
	}
	for _, row := range []struct {
		key string
		ts  time.Time
	}{{"expired", now.Add(-evaluation.DecisionRetention)}, {"active", now.Add(-evaluation.DecisionRetention + time.Second)}} {
		err := app.store.Catalog.ReleaseDecision.Create().SetReleaseKey(row.key).SetIndexerID("synthetic").SetTitle("Synthetic").
			SetTargetKind(releasedecision.TargetKindSlot).SetItemID(1).SetSlot(Slot).SetItemIds([]int{1}).SetGainItemIds([]int{}).
			SetVerdict(releasedecision.VerdictReject).SetCodes([]string{}).SetParams([]model.EvaluationFinding{}).
			SetProfileGen(0).SetLibraryGen(0).SetSource(releasedecision.SourceSearch).SetCreatedAt(row.ts).Exec(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = app.store.Catalog.GrabDecision.Create().SetItemID(movie.ID).SetSlot(Slot).SetReleaseKey(row.key).SetIndexerID("synthetic").
			SetTitle("Synthetic").SetProtocol(string(model.ProtocolUsenet)).SetSource(grabdecision.SourceRss).
			SetVerdict(grabdecision.VerdictRejected).SetCodes([]string{}).SetFindings([]model.EvaluationFinding{}).
			SetSlotVersion(1).SetCreatedAt(row.ts).Exec(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := app.store.Transact(ctx, func(tx *store.Tx) error { _, err := evaluation.PruneEvaluationHistory(ctx, tx, now); return err }); err != nil {
		t.Fatal(err)
	}
	blocks := app.store.Catalog.Blocklist.Query().Select(blocklist.FieldReleaseKey).StringsX(ctx)
	slices.Sort(blocks)
	if !slices.Equal(blocks, []string{"active", "permanent"}) {
		t.Fatalf("blocklist after prune %v", blocks)
	}
	decisions := app.store.Catalog.ReleaseDecision.Query().Select(releasedecision.FieldReleaseKey).StringsX(ctx)
	if !slices.Equal(decisions, []string{"active"}) {
		t.Fatalf("decisions after prune %v", decisions)
	}
	grabs := app.store.Catalog.GrabDecision.Query().Select(grabdecision.FieldReleaseKey).StringsX(ctx)
	if !slices.Equal(grabs, []string{"active"}) {
		t.Fatalf("grab decisions after prune %v", grabs)
	}
}
