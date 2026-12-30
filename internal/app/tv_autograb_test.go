package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// TestTVAutograb checks the TV grab transaction (04-evaluation §3.12–3.17):
// coverage-aware selection with a pack the commit refuses (EVL-085,
// EVL-094), per-Item delay holds and their resolve job (EVL-075, EVL-077,
// EVL-078), Fallback holds for superseded candidates (EVL-088) and the
// decision rows (EVL-099).
func TestTVAutograb(t *testing.T) { checkPlatformEngines(t, checkTVAutograb) }

func checkTVAutograb(t *testing.T, database store.DatabaseConfig) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	t.Cleanup(server.Close)
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		config.TVLibraryDir = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		if err := os.Mkdir(config.TVLibraryDir, 0700); err != nil {
			t.Fatal(err)
		}
	})
	app := h.core
	ctx := httpapi.WithPrincipal(t.Context(), access.Principal{UserID: "fixture-owner", Grants: []string{"*"}})
	db := app.store.Catalog
	aired := "2021-01-03"
	series, _, err := tvcatalog.IngestTVSeries(ctx, app.store, model.TVCatalogSeries{
		TVDBID: 101, Title: "Quiet Harbor", Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
		Seasons: []model.TVCatalogSeason{{TVDBID: 201, Number: 1, Episodes: []model.TVCatalogEpisode{
			{TVDBID: 301, Title: "Pilot", Number: 1, AirDate: &aired},
			{TVDBID: 302, Title: "Second", Number: 2, AirDate: &aired},
			{TVDBID: 303, Title: "Third", Number: 3, AirDate: &aired},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	season, err := app.store.TVSeason(ctx, series.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	rows := db.EpisodeInfo.Query().Where(episodeinfo.SeasonIDEQ(season.ID)).Order(episodeinfo.ByEpisodeNumber()).AllX(ctx)
	for _, row := range rows {
		db.Item.UpdateOneID(row.ID).SetRuntimeMin(42).SaveX(ctx)
		if _, err := app.setTVEpisodeMonitoring(ctx, strconv.FormatInt(series.ID, 10), strconv.FormatInt(row.ID, 10), true); err != nil {
			t.Fatal(err)
		}
	}
	slotIDs := map[int]int64{}
	for i, row := range rows {
		slotIDs[i+1] = db.ItemSlot.Query().Where(itemslot.ItemIDEQ(row.ID)).OnlyIDX(ctx)
	}
	slot := func(episode int) int64 { return slotIDs[episode] }
	placement := db.TitleSlot.Query().OnlyX(ctx)
	db.QualityProfile.UpdateOneID(placement.QualityProfileID).SetItems([]model.QualityProfileItem{
		{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		{Name: "Bluray-1080p", Qualities: []string{"Bluray-1080p"}, Allowed: true},
	}).SetCutoff("Bluray-1080p").SaveX(ctx)
	priority := 1
	index, _, err := app.CreateIndexer(t.Context(), gen.IndexerCreate{Name: "Synthetic TV", Driver: gen.IndexerDriver("newznab"),
		BaseUrl: server.URL, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey), Priority: &priority})
	if err != nil {
		t.Fatal(err)
	}
	indexerID := index.Id.String()

	now := time.Now().UTC().Truncate(time.Second)
	offer := func(name string, published time.Time) tv.Candidate {
		key := hex.EncodeToString([]byte(name))
		return tv.NewCandidate(managed.ManagedResultID(indexerID, key), indexerID, acquisition.Release{
			Key: key, Title: name, Size: 1_500_000_000, Download: server.URL + "/getnzb/" + key + ".nzb", PublishedAt: published,
		}, pendinggrab.SourceAutomatic, now)
	}
	run := func(source grabdecision.Source, at time.Time, offered ...tv.Candidate) tv.AutograbResult {
		t.Helper()
		var result tv.AutograbResult
		if err := app.store.Transact(ctx, func(tx *store.Tx) error {
			var err error
			result, err = app.tvSearch().AutograbEpisode(ctx, tx, slot(1), source, offered, at)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return result
	}
	latest := func(c tv.Candidate) *ent.GrabDecision {
		t.Helper()
		row, err := db.GrabDecision.Query().Where(grabdecision.ReleaseKeyEQ(c.Key)).Order(ent.Desc(grabdecision.FieldID)).First(ctx)
		if err != nil {
			t.Fatalf("decision for %s: %v", c.Release.Title, err)
		}
		return row
	}
	grabbedFor := func(episode int) []*ent.Download {
		return db.Download.Query().Where(download.HasTargetsWith(downloadtarget.ItemSlotIDEQ(slot(episode)))).AllX(ctx)
	}

	// Phase 1, no delay: the pack covers all three episodes and wins
	// selection, but its result ID is not a managed hash ID that the pack's
	// workers could revalidate, so the commit refuses it and selection runs
	// again and grabs the two singles. TestTVAutograbCommitsPack commits one.
	pack := offer("Quiet.Harbor.S01.1080p.WEB-DL.H264-Test", now)
	pilot := offer("Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Test", now)
	second := offer("Quiet.Harbor.S01E02.1080p.WEB-DL.H264-Test", now)
	result := run(grabdecision.SourceAutomatic, now, pack, pilot, second)
	if len(result.Grabbed) != 2 || len(result.Held) != 0 {
		for _, d := range db.GrabDecision.Query().AllX(ctx) {
			t.Logf("decision %s %s %v %+v", d.Title, d.Verdict, d.Codes, d.Findings)
		}
		t.Fatalf("phase 1 result %+v", result)
	}
	if got := latest(pack); got.Verdict != grabdecision.VerdictRejected || !slices.Contains(got.Codes, tv.TVCommitUnsupported) ||
		got.TitleSlotID == nil || *got.TitleSlotID != placement.ID || len(got.ItemSlotIds) != 3 {
		t.Fatalf("pack decision %+v", got)
	}
	for episode, c := range map[int]tv.Candidate{1: pilot, 2: second} {
		got := latest(c)
		downloads := grabbedFor(episode)
		if got.Verdict != grabdecision.VerdictGrabbed || got.DownloadID == nil || len(downloads) != 1 ||
			downloads[0].ID != *got.DownloadID || downloads[0].ReleaseID != c.Key ||
			!slices.Equal(got.GainItemSlotIds, []int64{slot(episode)}) {
			t.Fatalf("episode %d decision %+v downloads %+v", episode, got, downloads)
		}
	}
	if n := db.PendingGrab.Query().CountX(ctx); n != 0 {
		t.Fatalf("phase 1 left %d holds", n)
	}

	// Phase 2, a one-hour Usenet delay on the TV slot: two releases of
	// episode 3 are both deferred from their shared Item window.
	profile, err := app.CreateDelayProfile(t.Context(), gen.DelayProfileInput{Name: "Hour", PreferredProtocol: "usenet", UsenetDelaySeconds: 3600})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.ReplaceTVDelaySlot(t.Context(), placement.SlotDefinitionID, gen.DelaySlotInput{DelayProfileId: nullable.NewNullableWithValue(profile.Id)}); err != nil {
		t.Fatal(err)
	}
	web := offer("Quiet.Harbor.S01E03.1080p.WEB-DL.H264-Test", now.Add(-10*time.Minute))
	bluray := offer("Quiet.Harbor.S01E03.1080p.BluRay.H264-Test", now)
	result = run(grabdecision.SourceAutomatic, now, web, bluray)
	due := now.Add(50 * time.Minute)
	if len(result.Grabbed) != 0 || len(result.Held) != 2 || !result.DueAt.Equal(due) {
		t.Fatalf("phase 2 result %+v, want due %s", result, due)
	}
	holds := db.PendingGrab.Query().Order(ent.Asc(pendinggrab.FieldID)).AllX(ctx)
	if len(holds) != 2 {
		t.Fatalf("holds %+v", holds)
	}
	for _, hold := range holds {
		if hold.Reason != pendinggrab.ReasonDelay || !hold.DueAt.Equal(due) || !hold.WindowStart.Equal(now.Add(-10*time.Minute)) ||
			hold.TitleSlotID == nil || *hold.TitleSlotID != placement.ID || hold.SeasonID == nil || *hold.SeasonID != season.ID ||
			hold.ItemID != rows[2].ID || !slices.Equal(hold.ItemSlotIds, []int64{slot(3)}) {
			t.Fatalf("hold %+v", hold)
		}
	}
	if got := latest(bluray); got.Verdict != grabdecision.VerdictHeld || got.Until == nil || !got.Until.Equal(due) {
		t.Fatalf("held decision %+v", got)
	}
	listed := tvResolveJobs(t, app, ctx)
	if len(listed) != 1 || listed[0].TitleSlotID != placement.ID || listed[0].SeasonID != season.ID || listed[0].Due != due.Unix()+1 {
		t.Fatalf("resolve jobs %+v", listed)
	}

	// A resolve before the window ends keeps both holds.
	if result = run(grabdecision.SourceResolve, now.Add(30*time.Minute)); len(result.Grabbed) != 0 || len(result.Held) != 2 {
		t.Fatalf("early resolve %+v", result)
	}
	// After it, the Blu-ray is grabbed and the WEB-DL kept as a Fallback.
	if result = run(grabdecision.SourceResolve, now.Add(2*time.Hour)); len(result.Grabbed) != 1 || result.Grabbed[0].ReleaseID != bluray.Key {
		t.Fatalf("resolve %+v", result)
	}
	holds = db.PendingGrab.Query().AllX(ctx)
	if len(holds) != 1 || holds[0].ReleaseKey != web.Key || holds[0].Reason != pendinggrab.ReasonFallback || holds[0].ExpiresAt == nil ||
		holds[0].ReasonParams["code"] != "SupersededBy" {
		t.Fatalf("fallback holds %+v", holds)
	}
	if got := latest(web); got.Verdict != grabdecision.VerdictFallback || !slices.Contains(got.Codes, "SupersededBy") {
		t.Fatalf("fallback decision %+v", got)
	}

	// An unmonitored season voids its holds.
	if err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := tx.Catalog.TitleSlot.UpdateOneID(placement.ID).SetMonitored(false).Exec(ctx); err != nil {
			return err
		}
		_, err := app.tvSearch().Autograb(ctx, tx, placement.ID, season.ID, grabdecision.SourceResolve, nil, now.Add(3*time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := db.PendingGrab.Query().CountX(ctx); n != 0 {
		t.Fatalf("unmonitored season kept %d holds", n)
	}
}

func tvResolveJobs(t *testing.T, app *App, ctx context.Context) []tv.ResolveArgs {
	t.Helper()
	listed, err := app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds((tv.ResolveArgs{}).Kind()))
	if err != nil {
		t.Fatal(err)
	}
	var out []tv.ResolveArgs
	for _, job := range listed.Jobs {
		var args tv.ResolveArgs
		if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
			t.Fatal(err)
		}
		out = append(out, args)
	}
	return out
}
