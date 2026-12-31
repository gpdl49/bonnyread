package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// TestTVAutograbCommitsPack checks the automatic season pack commit
// (EVL-093, D30): a selected Usenet season pack becomes one pack Download
// with no season search or requester, whose targets are its gain episodes,
// and its submission is queued in the grab transaction. The submission
// worker's revalidation accepts it under the server's own authority.
func TestTVAutograbCommitsPack(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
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
		var slots []int64
		for _, row := range rows {
			db.Item.UpdateOneID(row.ID).SetRuntimeMin(42).SaveX(ctx)
			if _, err := app.setTVEpisodeMonitoring(ctx, strconv.FormatInt(series.ID, 10), strconv.FormatInt(row.ID, 10), true); err != nil {
				t.Fatal(err)
			}
			slots = append(slots, db.ItemSlot.Query().Where(itemslot.ItemIDEQ(row.ID)).OnlyIDX(ctx))
		}
		slices.Sort(slots)
		placement := db.TitleSlot.Query().OnlyX(ctx)
		db.QualityProfile.UpdateOneID(placement.QualityProfileID).SetItems([]model.QualityProfileItem{
			{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		}).SetCutoff("WEBDL-1080p").SaveX(ctx)
		priority := 1
		index, _, err := app.CreateIndexer(t.Context(), gen.IndexerCreate{Name: "Synthetic TV", Driver: gen.IndexerDriver("newznab"),
			BaseUrl: server.URL, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey), Priority: &priority})
		if err != nil {
			t.Fatal(err)
		}
		indexerID := index.Id.String()
		// The pack came from the server's own search: interactive search
		// is off for this indexer, which the revalidation must accept.
		indexerRow := db.Indexer.UpdateOneID(indexerID).SetEnableInteractiveSearch(false).SaveX(ctx)

		now := time.Now().UTC().Truncate(time.Second)
		name := "Quiet.Harbor.S01.1080p.WEB-DL.H264-Test"
		sum := sha256.Sum256([]byte(name))
		key := hex.EncodeToString(sum[:])
		pack := tv.NewCandidate(managed.ManagedResultID(indexerID, key), indexerID, acquisition.Release{
			Key: key, Title: name, Size: 4_500_000_000, Download: server.URL + "/getnzb/" + key + ".nzb", PublishedAt: now,
		}, pendinggrab.SourceAutomatic, now)
		grabPack := func() tv.AutograbResult {
			t.Helper()
			var result tv.AutograbResult
			if err := app.store.Transact(ctx, func(tx *store.Tx) error {
				var err error
				result, err = app.tvSearch().AutograbEpisode(ctx, tx, slots[0], grabdecision.SourceAutomatic, []tv.Candidate{pack}, now)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return result
		}
		db.ItemSlot.UpdateOneID(slots[2]).SetSearchHold(true).ExecX(ctx)
		if result := grabPack(); len(result.Grabbed) != 0 || db.Download.Query().ExistX(ctx) {
			t.Fatalf("automatic pack acquired an episode on hold: %+v", result)
		}
		if !db.ItemSlot.GetX(ctx, slots[2]).SearchHold {
			t.Fatal("the automatic grab cleared a held episode")
		}
		db.ItemSlot.UpdateOneID(slots[2]).SetSearchHold(false).ExecX(ctx)
		result := grabPack()
		if len(result.Grabbed) != 1 {
			for _, d := range db.GrabDecision.Query().AllX(ctx) {
				t.Logf("decision %s %s %v %+v", d.Title, d.Verdict, d.Codes, d.Findings)
			}
			t.Fatalf("automatic pack result %+v", result)
		}
		row, err := downloadrow.ReadTVPack(ctx, db, result.Grabbed[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		meta := row.Edges.TvPack
		var targets []int64
		for _, target := range row.Edges.Targets {
			targets = append(targets, target.ItemSlotID)
		}
		if row.Phase != download.PhaseSubmitting || row.ReleaseID != pack.Key || !meta.FullSeason ||
			meta.RequesterID != nil || meta.SearchJobID != nil || meta.SearchCreatedAt != nil ||
			meta.TitleSlotID != placement.ID || !slices.Equal(targets, slots) {
			t.Fatalf("automatic pack Download %+v, provenance %+v, targets %v", row, meta, targets)
		}
		source := wantDownloadNotice(t, db, row.ID, contract.Grabbed, "Quiet Harbor", "Season 1", "Episode 3: Grabbed")
		if source.Actor.Type != "system" || source.OwnerID != "" {
			t.Fatal("automatic pack grab has a requester")
		}
		decision := db.GrabDecision.Query().Where(grabdecision.ReleaseKeyEQ(pack.Key)).Order(ent.Desc(grabdecision.FieldID)).FirstX(ctx)
		if decision.Verdict != grabdecision.VerdictGrabbed || decision.DownloadID == nil || *decision.DownloadID != row.ID {
			t.Fatalf("pack decision %+v", decision)
		}
		jobs, err := app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds((tv.PackArgs{}).Kind()))
		if err != nil || len(jobs.Jobs) != 1 {
			t.Fatalf("automatic pack queued %v submission jobs (%v)", jobs, err)
		}

		// The submission worker revalidates under the server's authority:
		// no principal at all, as when the job runs.
		if err := app.store.Transact(t.Context(), func(tx *store.Tx) error {
			return app.tvPacks().ValidateSubmission(t.Context(), tx, row, indexerRow)
		}); err != nil {
			t.Fatalf("automatic pack failed revalidation: %v", err)
		}

		// Its gain slots are InFlight: the next automatic run grabs nothing
		// else for them.
		other := strings.Repeat("a", 64)
		single := tv.NewCandidate(managed.ManagedResultID(indexerID, other), indexerID, acquisition.Release{
			Key: other, Title: "Quiet.Harbor.S01E02.1080p.WEB-DL.H264-Test", Size: 1_500_000_000,
			Download: server.URL + "/getnzb/" + other + ".nzb", PublishedAt: now,
		}, pendinggrab.SourceAutomatic, now)
		if err := app.store.Transact(ctx, func(tx *store.Tx) error {
			result, err = app.tvSearch().AutograbEpisode(ctx, tx, slots[1], grabdecision.SourceAutomatic, []tv.Candidate{single}, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(result.Grabbed) != 0 || db.Download.Query().CountX(ctx) != 1 {
			t.Fatalf("an episode was grabbed beside the automatic pack: %+v", result)
		}
	})
}
