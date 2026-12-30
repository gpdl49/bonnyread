package catalog

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type identityLookup func(metadata.Ref) error

func (f identityLookup) Fetch(_ context.Context, ref metadata.Ref, _ metadata.FetchOpts) (metadata.Doc, error) {
	return nil, f(ref)
}

func seedIdentitySeries(t *testing.T, db *store.Store, id int64, episodes int) (*ent.Entity, tvassemble.Snapshot) {
	t.Helper()
	ctx := t.Context()
	value := strconv.FormatInt(id, 10)
	input := model.TVCatalogSeries{TVDBID: id, Title: "Series " + value}
	season := model.TVCatalogSeason{TVDBID: id + 1, Number: 1, Title: "Season 1"}
	snapshot := tvassemble.Snapshot{Series: tvassemble.Series{Ref: metadata.Ref{Source: "tvdb", Kind: metadata.Series, ID: value}, Name: input.Title}}
	target := tvassemble.Season{Ref: metadata.Ref{Source: "tvdb", Kind: metadata.Season, ID: strconv.FormatInt(id+1, 10)}, Number: 1, Name: "Season 1"}
	for n := 1; n <= episodes; n++ {
		episodeID := id + 1 + int64(n)
		name := fmt.Sprintf("Episode %d", n)
		season.Episodes = append(season.Episodes, model.TVCatalogEpisode{TVDBID: episodeID, Title: name, Number: n})
		target.Episodes = append(target.Episodes, tvassemble.Episode{Ref: metadata.Ref{Source: "tvdb", Kind: metadata.Episode,
			ID: strconv.FormatInt(episodeID, 10)}, Name: name, SeasonNumber: 1, EpisodeNumber: n})
	}
	input.Seasons = []model.TVCatalogSeason{season}
	snapshot.Seasons = []tvassemble.Season{target}
	row, _, err := IngestTVSeries(ctx, db, input)
	if err != nil {
		t.Fatal(err)
	}
	return row, snapshot
}

func lookupFixtureIdentity(t *testing.T, db *store.Store, namespace, value string) *ent.ExternalID {
	t.Helper()
	id, err := metadatarepo.FindIdentity(t.Context(), db.Catalog, "tvdb", namespace, value)
	if err != nil || id == nil {
		t.Fatalf("resolve TVDB %s %s: %+v, %v", namespace, value, id, err)
	}
	return id
}

func TestTVIdentityFold(t *testing.T) {
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		from, old := seedIdentitySeries(t, db, 100, 2)
		to, current := seedIdentitySeries(t, db, 200, 2)
		root := t.TempDir()
		db.Catalog.RootFolder.Create().SetID("fold-root").SetPath(root).SetMediaKind(rootfolder.MediaKindTv).SetMarker(uuid.New()).ExecX(ctx)
		db.Catalog.SlotDefinition.Create().SetID("fold-slot").SetName("Fold slot").SetMediaKind(slotdefinition.MediaKindTv).
			SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("tv").ExecX(ctx)
		paths := map[int64]string{}
		slots := map[int64]*ent.ItemSlot{}
		for i, pair := range []struct {
			id  int64
			doc tvassemble.Snapshot
		}{{from.ID, old}, {to.ID, current}} {
			owner := db.Catalog.Title.Create().SetEntityID(pair.id).SetKind(title.KindSeries).SetMediaKind(title.MediaKindTv).SetSeriesType("standard").SaveX(ctx)
			layout := db.Catalog.TitleSlot.Create().SetTitleID(owner.ID).SetRootFolderID("fold-root").SetSlotDefinitionID("fold-slot").
				SetPath(fmt.Sprintf("series%d", i)).SetQualityProfileID(1).SetMonitored(i == 1).SaveX(ctx)
			episode := lookupFixtureIdentity(t, db, "episode", pair.doc.Seasons[0].Episodes[0].Ref.ID)
			slot := db.Catalog.ItemSlot.Create().SetItemID(*episode.ItemID).SetTitleSlotID(layout.ID).
				SetSlotDefinitionID("fold-slot").SetMonitored(i == 1).SaveX(ctx)
			path := fmt.Sprintf("episode-%d.mkv", i)
			if err := os.WriteFile(filepath.Join(root, path), []byte(path), 0600); err != nil {
				t.Fatal(err)
			}
			file := db.Catalog.CatalogFile.Create().SetRootFolderID("fold-root").SetTitleSlotID(layout.ID).
				SetPath(path).SetSizeBytes(int64(len(path))).SaveX(ctx)
			db.Catalog.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(slot.ID).ExecX(ctx)
			slots[pair.id], paths[file.ID] = slot, path
		}
		fromID := lookupFixtureIdentity(t, db, "series", "100")
		seasonFrom := lookupFixtureIdentity(t, db, "season", "101")
		intent := db.Catalog.Intent.Create().SetEntityID(from.ID).SetTargetKey(model.EntityTargetKey(from.ID)).
			SetOrigin("user_request").SetStatus("approved").SetSlotDefinitionID("fold-slot").SaveX(ctx)
		db.Catalog.IntentScope.Create().SetIntentID(intent.ID).SetEntityID(*seasonFrom.EntityID).ExecX(ctx)
		follow := db.Catalog.Follow.Create().SetEntityID(from.ID).SetSlotDefinitionID("fold-slot").SetAdmission("all").
			SetMonitor("all").SetSearchOnAdd(false).SaveX(ctx)
		db.Catalog.Download.Create().SetID("active-episode").SetReleaseTitle("Fixture series").SetReleaseID("fixture").
			SetNzbURL("https://example.invalid/nzb").SetPhase(download.PhaseDownloading).ExecX(ctx)
		if _, err := downloadrow.AddDownloadTargets(ctx, db.Catalog, "active-episode", slots[from.ID].ID); err != nil {
			t.Fatal(err)
		}
		makePlan := func(fetch identityLookup, confirmed []metadata.EpisodePair) *TVFoldPlan {
			t.Helper()
			plan, err := PrepareTVFold(ctx, db, fromID, current, fetch, confirmed)
			if err != nil {
				t.Fatal(err)
			}
			return plan
		}
		apply := func(plan *TVFoldPlan, fail error) error {
			t.Helper()
			return db.Transact(ctx, func(tx *store.Tx) error {
				if err := plan.Apply(ctx, tx, time.Now()); err != nil {
					return err
				}
				return fail
			})
		}
		for _, tc := range []struct {
			name  string
			fetch identityLookup
		}{
			{"distinct live IDs", func(metadata.Ref) error { return nil }},
			{"provider outage", func(metadata.Ref) error { return context.DeadlineExceeded }},
		} {
			plan := makePlan(tc.fetch, nil)
			if !plan.Blocked || !errors.Is(apply(plan, nil), ErrTVFoldBlocked) {
				t.Fatalf("%s incorrectly allowed a fold", tc.name)
			}
		}
		lookup := func(ref metadata.Ref) error {
			if ref.ID == "102" {
				return &metadata.RedirectedError{To: current.Seasons[0].Episodes[0].Ref}
			}
			return metadata.ErrNotFound
		}
		plan := makePlan(lookup, nil)
		if plan.Blocked || plan.Episodes[0].Verdict != "redirected" || plan.Episodes[1].Verdict != "matched" {
			t.Fatalf("confirmed mapping: %+v", plan.Episodes)
		}
		abort := errors.New("simulated fold rollback")
		if err := apply(plan, abort); !errors.Is(err, abort) {
			t.Fatalf("fold rollback: %v", err)
		}
		if old := lookupFixtureIdentity(t, db, "series", "100"); *old.EntityID != from.ID || old.State != "active" {
			t.Fatal("rollback changed the source identity")
		}
		if err := apply(plan, nil); err != nil {
			t.Fatal(err)
		}
		if old := lookupFixtureIdentity(t, db, "series", "100"); *old.EntityID != to.ID || old.State != "merged" {
			t.Fatalf("series alias: %+v", old)
		}
		episode := lookupFixtureIdentity(t, db, "episode", "202")
		if got := db.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(*episode.ItemID)).OnlyX(ctx); got.ID != slots[from.ID].ID ||
			!got.Monitored || got.Coverage != itemslot.CoverageComplete {
			t.Fatalf("surviving episode slot: %+v", got)
		}
		if id, err := downloadrow.DownloadItemID(ctx, db.Catalog, "active-episode"); err != nil || id != *episode.ItemID {
			t.Fatalf("active episode target: %d, %v", id, err)
		}
		if got := db.Catalog.Intent.GetX(ctx, intent.ID); *got.EntityID != to.ID || got.TargetKey != model.EntityTargetKey(to.ID) {
			t.Fatalf("request after fold: %+v", got)
		}
		if db.Catalog.Follow.GetX(ctx, follow.ID).EntityID != to.ID || db.Catalog.Event.Query().Where(event.TypeEQ(metadatarepo.EntityMerged)).CountX(ctx) != 1 {
			t.Fatal("follow or merge event missing")
		}
		for id, path := range paths {
			data, err := os.ReadFile(filepath.Join(root, path))
			if err != nil || string(data) != path || db.Catalog.CatalogFile.GetX(ctx, id).Path != path {
				t.Fatalf("file %d changed: %q, %v", id, data, err)
			}
		}
		if db.Catalog.CatalogFileLink.Query().CountX(ctx) != 2 {
			t.Fatal("a file link was lost")
		}
	})
}

func TestTVIdentityFold1000EpisodesSQLite(t *testing.T) {
	db, err := store.OpenConfigured(t.Context(), t.TempDir(), store.DatabaseConfig{}, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, _ = seedIdentitySeries(t, db, 10000, 1000)
	to, snapshot := seedIdentitySeries(t, db, 20000, 1000)
	id := lookupFixtureIdentity(t, db, "series", "10000")
	plan, err := PrepareTVFold(t.Context(), db, id, snapshot, identityLookup(func(metadata.Ref) error { return metadata.ErrNotFound }), nil)
	if err != nil || plan.Blocked {
		t.Fatalf("plan: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	start := time.Now()
	err = db.Transact(ctx, func(tx *store.Tx) error { return plan.Apply(ctx, tx, time.Now()) })
	t.Logf("SQLite 1,000 episode pairs in one transaction: %s", time.Since(start))
	if err != nil {
		t.Fatal(err)
	}
	if got := db.Catalog.Item.Query().CountX(ctx); got != 1000 {
		t.Fatalf("episode count: %d", got)
	}
	if got := lookupFixtureIdentity(t, db, "series", "10000"); *got.EntityID != to.ID {
		t.Fatalf("alias: %+v", got)
	}
}
