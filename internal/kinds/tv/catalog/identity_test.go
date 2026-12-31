package catalog

import (
	"context"
	"encoding/json"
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
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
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
		importSlots := map[int64]*ent.ItemSlot{}
		for i, pair := range []struct {
			id  int64
			doc tvassemble.Snapshot
		}{{from.ID, old}, {to.ID, current}} {
			owner := db.Catalog.Title.Create().SetEntityID(pair.id).SetKind(title.KindSeries).SetMediaKind(title.MediaKindTv).SetSeriesType("standard").SaveX(ctx)
			layout := db.Catalog.TitleSlot.Create().SetTitleID(owner.ID).SetRootFolderID("fold-root").SetSlotDefinitionID("fold-slot").
				SetPath(fmt.Sprintf("series%d", i)).SetQualityProfileID(1).SetMonitored(i == 1).SaveX(ctx)
			episode := lookupFixtureIdentity(t, db, "episode", pair.doc.Seasons[0].Episodes[0].Ref.ID)
			slot := db.Catalog.ItemSlot.Create().SetItemID(*episode.ItemID).SetTitleSlotID(layout.ID).
				SetSlotDefinitionID("fold-slot").SetMonitored(i == 1).SetSearchHold(i == 0).SaveX(ctx)
			next := lookupFixtureIdentity(t, db, "episode", pair.doc.Seasons[0].Episodes[1].Ref.ID)
			importSlots[pair.id] = db.Catalog.ItemSlot.Create().SetItemID(*next.ItemID).SetTitleSlotID(layout.ID).
				SetSlotDefinitionID("fold-slot").SetMonitored(true).SetSearchHold(i == 1).SaveX(ctx)
			path := fmt.Sprintf("episode-%d.mkv", i)
			if err := os.WriteFile(filepath.Join(root, path), []byte(path), 0600); err != nil {
				t.Fatal(err)
			}
			file := db.Catalog.CatalogFile.Create().SetRootFolderID("fold-root").SetTitleSlotID(layout.ID).
				SetPath(path).SetSizeBytes(int64(len(path))).SaveX(ctx)
			db.Catalog.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(slot.ID).ExecX(ctx)
			slots[pair.id], paths[file.ID] = slot, path
		}
		db.Catalog.SlotDefinition.Create().SetID("fold-other").SetName("Other").SetMediaKind(slotdefinition.MediaKindTv).
			SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("other").ExecX(ctx)
		fromLayout := db.Catalog.TitleSlot.GetX(ctx, slots[from.ID].TitleSlotID)
		otherLayout := db.Catalog.TitleSlot.Create().SetTitleID(fromLayout.TitleID).SetRootFolderID("fold-root").
			SetSlotDefinitionID("fold-other").SetPath("other").SetQualityProfileID(1).SaveX(ctx)
		unpaired := db.Catalog.ItemSlot.Create().SetItemID(importSlots[from.ID].ItemID).SetTitleSlotID(otherLayout.ID).
			SetSlotDefinitionID("fold-other").SetMonitored(false).SetSearchHold(true).SaveX(ctx)
		fromID := lookupFixtureIdentity(t, db, "series", "100")
		seasonFrom := lookupFixtureIdentity(t, db, "season", "101")
		intent := db.Catalog.Intent.Create().SetEntityID(from.ID).SetTargetKey(model.EntityTargetKey(from.ID)).
			SetOrigin("user_request").SetStatus("approved").SetSlotDefinitionID("fold-slot").SaveX(ctx)
		db.Catalog.IntentScope.Create().SetIntentID(intent.ID).SetEntityID(*seasonFrom.EntityID).ExecX(ctx)
		follow := db.Catalog.Follow.Create().SetEntityID(from.ID).SetSlotDefinitionID("fold-slot").SetAdmission("all").
			SetMonitor("all").SetSearchOnAdd(false).SaveX(ctx)
		db.Catalog.Download.Create().SetID("active-episode").SetReleaseTitle("Fixture series").SetReleaseID("fixture").
			SetNzbURL("https://example.invalid/nzb").SetPhase(download.PhaseImporting).
			SetRootFolderID("fold-root").SetLibraryPath("finished.mkv").SetSourcePath("fixture/finished.mkv").
			SetSizeBytes(12).SetSha256("fixture-fingerprint").ExecX(ctx)
		if _, err := downloadrow.AddDownloadTargets(ctx, db.Catalog, "active-episode", importSlots[from.ID].ID); err != nil {
			t.Fatal(err)
		}
		db.Catalog.Download.Create().SetID("second-episode").SetReleaseTitle("Fixture second release").SetReleaseID("fixture-2").
			SetNzbURL("https://example.invalid/nzb2").SetPhase(download.PhaseImporting).
			SetRootFolderID("fold-root").SetLibraryPath("second.mkv").SetSourcePath("fixture/second.mkv").
			SetSizeBytes(12).SetSha256("fixture-fingerprint").ExecX(ctx)
		if _, err := downloadrow.AddDownloadTargets(ctx, db.Catalog, "second-episode", importSlots[to.ID].ID); err != nil {
			t.Fatal(err)
		}
		at := time.Now()
		hold := db.Catalog.PendingGrab.Create().SetItemID(importSlots[to.ID].ItemID).SetSlot("fold-slot").
			SetTitle("Fixture episode candidate").SetReleaseKey("held").SetIndexerID("fixture").SetRelease(model.IndexerRelease{}).
			SetSource(pendinggrab.SourceRss).SetReason(pendinggrab.ReasonDelay).SetFirstSeenAt(at).SetWindowStart(at).SetDueAt(at).
			SetTitleSlotID(importSlots[to.ID].TitleSlotID).SetSeasonID(*lookupFixtureIdentity(t, db, "season", "201").EntityID).
			SetItemSlotIds([]int64{importSlots[to.ID].ID}).SaveX(ctx)
		db.Catalog.Download.Create().SetID("recorded-pack").SetReleaseTitle("Fixture pack").SetReleaseID("fixture-pack").
			SetNzbURL("https://example.invalid/nzb").SetPhase(download.PhaseImported).ExecX(ctx)
		pack := db.Catalog.TVPackDownload.Create().SetDownloadID("recorded-pack").SetReleaseID("fixture-pack").
			SetTitleSlotID(slots[to.ID].TitleSlotID).SetSeasonID(*lookupFixtureIdentity(t, db, "season", "201").EntityID).
			SetRootFolderID("fold-root").SetPlacementPath("series1").SetFullSeason(true).
			SetOfferSnapshot(&model.TVPackOffer{TitleSlotID: slots[to.ID].TitleSlotID,
				SeasonID:     *lookupFixtureIdentity(t, db, "season", "201").EntityID,
				SeasonNumber: 1, TVDBID: 200, RootID: "fold-root", Path: "series1", FullSeason: true,
				Targets: []model.TVPackTarget{{ItemSlotID: slots[to.ID].ID, Episode: 1, Gain: true},
					{ItemSlotID: importSlots[to.ID].ID, Episode: 2, Gain: true}}}).SaveX(ctx)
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
		live := identityLookup(func(metadata.Ref) error { return nil })
		pairs := []metadata.EpisodePair{{From: "102", To: "202"}, {From: "103", To: "203"}}
		if !makePlan(live, pairs[:1]).Blocked {
			t.Fatal("one manual confirmation cleared another episode's conflict")
		}
		if manual := makePlan(live, pairs); manual.Blocked || manual.Episodes[0].Verdict != "confirmed" || manual.Episodes[1].Verdict != "confirmed" {
			t.Fatalf("individual confirmations did not resolve their own pairs: %+v", manual.Episodes)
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
			!got.Monitored || got.SearchHold || got.Coverage != itemslot.CoverageComplete {
			t.Fatalf("surviving episode slot: %+v", got)
		}
		foldedSlot := db.Catalog.ItemSlot.GetX(ctx, importSlots[from.ID].ID)
		if !foldedSlot.SearchHold || !foldedSlot.Monitored || foldedSlot.Coverage != itemslot.CoverageNone {
			t.Fatalf("uncovered collision lost the hold: %+v", foldedSlot)
		}
		movedSlot := db.Catalog.ItemSlot.GetX(ctx, unpaired.ID)
		if movedSlot.ItemID != foldedSlot.ItemID || !movedSlot.SearchHold || movedSlot.Monitored {
			t.Fatalf("held slot did not move intact: %+v", movedSlot)
		}
		if id, err := downloadrow.DownloadItemID(ctx, db.Catalog, "active-episode"); err != nil || id != *lookupFixtureIdentity(t, db, "episode", "203").ItemID {
			t.Fatalf("active episode target: %d, %v", id, err)
		}
		if slot, err := downloadrow.DownloadItemSlot(ctx, db.Catalog, "second-episode"); err != nil || slot != importSlots[from.ID].ID {
			t.Fatalf("second pending download: %d, %v", slot, err)
		}
		if got := db.Catalog.PendingGrab.GetX(ctx, hold.ID); *got.SeasonID != *seasonFrom.EntityID ||
			*got.TitleSlotID != importSlots[from.ID].TitleSlotID || len(got.ItemSlotIds) != 1 || got.ItemSlotIds[0] != importSlots[from.ID].ID {
			t.Fatalf("held candidate did not follow the surviving slot and season: %+v", got)
		}
		recorded := db.Catalog.TVPackDownload.GetX(ctx, pack.ID)
		if recorded.TitleSlotID != slots[from.ID].TitleSlotID || recorded.SeasonID != *seasonFrom.EntityID ||
			recorded.OfferSnapshot.TitleSlotID != recorded.TitleSlotID || recorded.OfferSnapshot.SeasonID != recorded.SeasonID ||
			recorded.OfferSnapshot.Targets[0].ItemSlotID != slots[from.ID].ID ||
			recorded.OfferSnapshot.Targets[1].ItemSlotID != importSlots[from.ID].ID ||
			recorded.OfferSnapshot.Path != "series1" {
			t.Fatalf("pack reservation lost its targets or pinned path: %+v", recorded.OfferSnapshot)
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
		if db.Catalog.CatalogFileLink.Query().CountX(ctx) != 1 {
			t.Fatal("the episode slot must keep exactly one present file")
		}
		kept := db.Catalog.CatalogFileLink.Query().OnlyX(ctx)
		if paths[kept.FileID] != "episode-0.mkv" || db.Catalog.CatalogFile.Query().Where(catalogfile.TitleSlotIDIsNil()).CountX(ctx) != 1 {
			t.Fatal("the older slot should keep its file and leave the other unmapped")
		}
		if err := os.WriteFile(filepath.Join(root, "finished.mkv"), []byte("fixture file"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			_, _, err := CompleteTVImport(ctx, tx, "active-episode", 1, store.FileTransfer{})
			return err
		}); !errors.Is(err, store.ErrTVDownloadStale) {
			t.Fatalf("pre-fold import version: %v", err)
		}
		version := db.Catalog.Download.GetX(ctx, "active-episode").Version
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			_, _, err := CompleteTVImport(ctx, tx, "active-episode", version, store.FileTransfer{})
			return err
		}); err != nil {
			t.Fatalf("import did not record on the surviving episode: %v", err)
		}
		if got := db.Catalog.Download.GetX(ctx, "active-episode"); got.Phase != download.PhaseImported {
			t.Fatalf("download phase after import: %s", got.Phase)
		}
		second := db.Catalog.Download.GetX(ctx, "second-episode")
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			_, _, err := CompleteTVImport(ctx, tx, second.ID, second.Version, store.FileTransfer{})
			if errors.Is(err, ErrTVImportSlotCovered) {
				return downloadrow.TransitionDownload(ctx, tx.Catalog, second.ID, second.Version, second.Phase, download.PhaseImportBlocked, "slot_covered")
			}
			return fmt.Errorf("second import should be refused before recording: %w", err)
		}); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(filepath.Join(root, "finished.mkv")); err != nil || string(data) != "fixture file" {
			t.Fatalf("first file after refusing a second import: %q, %v", data, err)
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
	// A hang guard: this takes under a second, but the race detector slows SQLite more than 20 times.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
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

func TestTVIdentityDeletionAndRekey(t *testing.T) {
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		series, snapshot := seedIdentitySeries(t, db, 500, 3)
		kept := lookupFixtureIdentity(t, db, "episode", "502")
		purged := lookupFixtureIdentity(t, db, "episode", "503")
		db.Catalog.SlotDefinition.Create().SetID("delete-slot").SetName("Delete slot").SetMediaKind(slotdefinition.MediaKindTv).
			SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("tv").ExecX(ctx)
		root := t.TempDir()
		db.Catalog.RootFolder.Create().SetID("delete-root").SetPath(root).SetMediaKind(rootfolder.MediaKindTv).SetMarker(uuid.New()).ExecX(ctx)
		titleRow := db.Catalog.Title.Create().SetEntityID(series.ID).SetKind(title.KindSeries).SetMediaKind(title.MediaKindTv).SetSeriesType("standard").SaveX(ctx)
		layout := db.Catalog.TitleSlot.Create().SetTitleID(titleRow.ID).SetRootFolderID("delete-root").SetSlotDefinitionID("delete-slot").
			SetPath("series").SetQualityProfileID(1).SetMonitored(true).SaveX(ctx)
		renumbered := lookupFixtureIdentity(t, db, "episode", "504")
		links := make(map[int64]*ent.CatalogFileLink)
		requests := make(map[int64]*ent.Intent)
		for _, id := range []int64{*kept.ItemID, *renumbered.ItemID} {
			slot := db.Catalog.ItemSlot.Create().SetItemID(id).SetTitleSlotID(layout.ID).SetSlotDefinitionID("delete-slot").SetMonitored(true).SaveX(ctx)
			filename := fmt.Sprintf("original-%d.mkv", id)
			if err := os.WriteFile(filepath.Join(root, filename), []byte(filename), 0600); err != nil {
				t.Fatal(err)
			}
			file := db.Catalog.CatalogFile.Create().SetRootFolderID("delete-root").SetTitleSlotID(layout.ID).
				SetPath(filename).SetSizeBytes(int64(len(filename))).SaveX(ctx)
			links[id] = db.Catalog.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(slot.ID).SaveX(ctx)
			requests[id] = db.Catalog.Intent.Create().SetOrigin("user_request").SetStatus("approved").SetItemID(id).
				SetTargetKey(model.ItemTargetKey(id)).SetSlotDefinitionID("delete-slot").SaveX(ctx)
		}
		input := model.TVCatalogSeries{TVDBID: 500, Title: "Series 500", FetchStartedAt: time.Now(),
			Seasons: []model.TVCatalogSeason{{TVDBID: 501, Number: 1, Title: "Season 1",
				Episodes: []model.TVCatalogEpisode{{TVDBID: 504, Number: 1, Title: "Episode 3"}}}}}
		if _, err := PrepareTVChildVerdicts(ctx, db, series.ID, input, identityLookup(func(metadata.Ref) error {
			return context.DeadlineExceeded
		})); err == nil {
			t.Fatal("provider outage did not block stale catalogue changes")
		}
		empty := input
		empty.Seasons = nil
		if verdicts, err := PrepareTVChildVerdicts(ctx, db, series.ID, empty, identityLookup(func(metadata.Ref) error {
			t.Fatal("empty list caused a child lookup")
			return nil
		})); err != nil || len(verdicts.changes) != 0 {
			t.Fatalf("empty list: %+v, %v", verdicts, err)
		}
		verdicts, err := PrepareTVChildVerdicts(ctx, db, series.ID, input, identityLookup(func(metadata.Ref) error { return metadata.ErrNotFound }))
		if err != nil {
			t.Fatal(err)
		}
		input.FetchStartedAt = time.Now()
		if _, err := RefreshTVSeriesWithVerdicts(ctx, db, input, verdicts); err != nil {
			t.Fatal(err)
		}
		if got := db.Catalog.Item.GetX(ctx, *kept.ItemID); got.CatalogState != "tombstoned" {
			t.Fatalf("referenced episode was not tombstoned: %+v", got)
		}
		if _, err := db.Catalog.Item.Get(ctx, *purged.ItemID); !ent.IsNotFound(err) {
			t.Fatalf("unreferenced episode survived deletion: %v", err)
		}
		if got := tvEpisode(t, db, 504); got.EpisodeNumber != 1 || got.ID != *renumbered.ItemID {
			t.Fatalf("surviving episode did not reuse the number: %+v", got)
		}
		for id, link := range links {
			if got := db.Catalog.CatalogFileLink.GetX(ctx, link.ID); got.FileID != link.FileID || got.ItemSlotID != link.ItemSlotID {
				t.Fatalf("episode %d changed its file link: %+v", id, got)
			}
			if got := db.Catalog.ItemSlot.GetX(ctx, link.ItemSlotID); got.ItemID != id || !got.Monitored {
				t.Fatalf("episode %d lost its monitored slot: %+v", id, got)
			}
			if got := db.Catalog.Intent.GetX(ctx, requests[id].ID); *got.ItemID != id {
				t.Fatalf("episode %d lost its request: %+v", id, got)
			}
			filename := db.Catalog.CatalogFile.GetX(ctx, link.FileID).Path
			if payload, err := os.ReadFile(filepath.Join(root, filename)); err != nil || string(payload) != filename {
				t.Fatalf("episode %d changed its media: %q, %v", id, payload, err)
			}
		}
		rootID := lookupFixtureIdentity(t, db, "series", "500")
		if err := db.Transact(ctx, func(tx *store.Tx) error { return DeleteUpstreamTV(ctx, tx, rootID, time.Now()) }); err != nil {
			t.Fatal(err)
		}
		snapshot.Series.Ref.ID = "600"
		rootID = lookupFixtureIdentity(t, db, "series", "500")
		plan, err := PrepareTVFold(ctx, db, rootID, snapshot, identityLookup(func(metadata.Ref) error {
			t.Fatal("a re-key queried child episodes")
			return nil
		}), nil)
		if err != nil || plan.Blocked {
			t.Fatalf("re-link plan: %v", err)
		}
		if err := db.Transact(ctx, func(tx *store.Tx) error { return plan.Apply(ctx, tx, time.Now()) }); err != nil {
			t.Fatal(err)
		}
		if key := lookupFixtureIdentity(t, db, "series", "600"); *key.EntityID != series.ID || key.State != "active" {
			t.Fatalf("re-link did not re-key the original series: %+v", key)
		}
		for _, next := range []string{"700", "800"} {
			from := lookupFixtureIdentity(t, db, "series", snapshot.Series.Ref.ID)
			snapshot.Series.Ref.ID = next
			plan, err := PrepareTVFold(ctx, db, from, snapshot, identityLookup(func(metadata.Ref) error { return nil }), nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Transact(ctx, func(tx *store.Tx) error { return plan.Apply(ctx, tx, time.Now()) }); err != nil {
				t.Fatal(err)
			}
		}
		if got := db.Catalog.Event.Query().Where(event.TypeEQ(metadatarepo.IdentityRekeyed)).CountX(ctx); got != 3 {
			t.Fatalf("re-key events: %d", got)
		}
		for _, oldValue := range []string{"500", "600", "700"} {
			id := lookupFixtureIdentity(t, db, "series", oldValue)
			if id.State != "merged" || *id.EntityID != series.ID || *id.MergedIntoValue != "800" {
				t.Fatalf("historical identity did not follow the chain: %+v", id)
			}
		}
	})
}

func TestTVIdentityChildRedirectPublishesSeriesRekey(t *testing.T) {
	for _, test := range []struct {
		name       string
		target     int64
		keepSecond bool
	}{{"re-key", 505, true}, {"fold", 503, false}} {
		t.Run(test.name, func(t *testing.T) {
			eachTVEngine(t, func(t *testing.T, db *store.Store) {
				ctx := t.Context()
				series, _ := seedIdentitySeries(t, db, 500, 2)
				original := lookupFixtureIdentity(t, db, "episode", "502")
				c := db.Catalog
				owner := c.Title.Create().SetEntityID(series.ID).SetKind(title.KindSeries).SetMediaKind(title.MediaKindTv).SetSeriesType("standard").SaveX(ctx)
				c.RootFolder.Create().SetID("follow-root").SetPath(t.TempDir()).SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).ExecX(ctx)
				c.SlotDefinition.Create().SetID("follow-slot").SetName("Follow").SetMediaKind(slotdefinition.MediaKindTv).
					SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("follow").ExecX(ctx)
				c.TitleSlot.Create().SetTitleID(owner.ID).SetRootFolderID("follow-root").SetSlotDefinitionID("follow-slot").
					SetPath("follow").SetQualityProfileID(1).ExecX(ctx)
				c.Follow.Create().SetEntityID(series.ID).SetSlotDefinitionID("follow-slot").SetAdmission("all").SetMonitor("all").SetSearchOnAdd(true).ExecX(ctx)
				season := model.TVCatalogSeason{TVDBID: 501, Number: 1, Title: "Season 1",
					Episodes: []model.TVCatalogEpisode{{TVDBID: test.target, Number: 1, Title: "Episode 1"}}}
				if test.keepSecond {
					season.Episodes = append(season.Episodes, model.TVCatalogEpisode{TVDBID: 503, Number: 2, Title: "Episode 2"})
				}
				input := model.TVCatalogSeries{TVDBID: 500, Title: series.Title, Seasons: []model.TVCatalogSeason{season}, FetchStartedAt: time.Now()}
				verdicts, err := PrepareTVChildVerdicts(ctx, db, series.ID, input, identityLookup(func(ref metadata.Ref) error {
					if ref.ID != "502" {
						t.Fatalf("unexpected lookup of %s", ref.ID)
					}
					return &metadata.RedirectedError{To: metadata.Ref{Source: "tvdb", Kind: metadata.Episode, ID: strconv.FormatInt(test.target, 10)}}
				}))
				if err != nil {
					t.Fatal(err)
				}
				abort := errors.New("simulated subscriber error")
				db.OnPublish = func(ctx context.Context, tx *store.Tx, published *ent.Event) error {
					if published.Type != metadatarepo.IdentityRekeyed {
						return nil
					}
					id, err := metadatarepo.FindIdentity(ctx, tx.Catalog, "tvdb", "episode", strconv.FormatInt(test.target, 10))
					if err != nil || id == nil || *id.ItemID != *original.ItemID {
						t.Fatalf("subscriber saw an unapplied child redirect: %+v, %v", id, err)
					}
					return abort
				}
				if _, err := RefreshTVSeriesWithVerdicts(ctx, db, input, verdicts); !errors.Is(err, abort) {
					t.Fatalf("subscriber error did not abort the refresh: %v", err)
				}
				db.OnPublish = nil
				if id := lookupFixtureIdentity(t, db, "episode", "502"); id.State != "active" {
					t.Fatal("the child redirect survived a failed publication")
				}
				// Applying and replaying the same provider snapshot publishes
				// one event, even though there is no descriptive delta.
				for range 2 {
					if _, err := RefreshTVSeriesWithVerdicts(ctx, db, input, verdicts); err != nil {
						t.Fatal(err)
					}
				}
				rekey := db.Catalog.Event.Query().Where(event.TypeEQ(metadatarepo.IdentityRekeyed), event.TopicEQ("tv")).OnlyX(ctx)
				var payload struct{ From, To string }
				if err := json.Unmarshal(rekey.Data, &payload); err != nil || payload.From != strconv.FormatInt(series.ID, 10) || payload.To != payload.From {
					t.Fatalf("series re-key payload = %s, %v", rekey.Data, err)
				}
				if db.Catalog.Event.Query().Where(event.TypeEQ(TVRefreshedEvent)).ExistX(ctx) {
					t.Fatal("the redirect changed the descriptive refresh delta")
				}
				target := lookupFixtureIdentity(t, db, "episode", strconv.FormatInt(test.target, 10))
				if *target.ItemID != *original.ItemID {
					t.Fatal("the child redirect replaced the original episode row")
				}
				if c.ItemSlot.Query().ExistX(ctx) || c.SearchIntent.Query().ExistX(ctx) ||
					c.Event.Query().Where(event.TypeEQ("late_members.appeared")).ExistX(ctx) {
					t.Fatal("provider redirect was admitted to the follow again")
				}
			})
		})
	}
}
