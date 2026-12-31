package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type tvFoldTargets map[string]string

func (targets tvFoldTargets) Fetch(_ context.Context, ref metadata.Ref, _ metadata.FetchOpts) (metadata.Doc, error) {
	if id, known := targets[ref.ID]; known {
		if id == "" {
			return nil, metadata.ErrNotFound
		}
		ref.ID = id
		return nil, &metadata.RedirectedError{To: ref}
	}
	return nil, fmt.Errorf("unexpected episode lookup %s", ref.ID)
}

// foldedTVTarget adds a second placement with the same episodes. The
// provider mapping is by episode ID even when the broadcast's number changes.
func foldedTVTarget(f *tvWorkerFixture, numbers map[int]int, names map[int]string, keepDestinationSlot bool) (func() error, map[int]*ent.ItemSlot) {
	f.Helper()
	ctx, db := f.Context(), f.app.store
	const destination = "shows/surviving-placement"
	rootID := f.place.RootFolderID
	if keepDestinationSlot {
		rootID = "surviving-tv-root"
		path, err := filepath.EvalSymlinks(f.TempDir())
		f.must(err)
		root, err := os.OpenRoot(path)
		f.must(err)
		defer root.Close()
		marker := uuid.New()
		f.must(placement.CreateMarker(root, marker))
		db.Catalog.RootFolder.Create().SetID(rootID).SetPath(path).SetMarker(marker).SetMediaKind(rootfolder.MediaKindTv).ExecX(ctx)
	}
	input := model.TVCatalogSeries{TVDBID: 102, Title: "Surviving Signal", OriginalLanguage: "spa",
		Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"}}
	inputSeason := model.TVCatalogSeason{TVDBID: 202, Number: 1, Title: "Season 1"}
	view := tvassemble.Snapshot{Series: tvassemble.Series{Ref: metadata.Ref{Source: "tvdb", Kind: metadata.Series, ID: "102"},
		Name: input.Title, OriginalLanguage: input.OriginalLanguage}}
	viewSeason := tvassemble.Season{Ref: metadata.Ref{Source: "tvdb", Kind: metadata.Season, ID: "202"}, Number: 1, Name: inputSeason.Title}
	targets := tvFoldTargets{}
	infos := db.Catalog.Item.Query().Where(item.ContainerIDEQ(f.info.SeasonID)).WithEpisodeInfo().AllX(ctx)
	for _, row := range infos {
		old := row.Edges.EpisodeInfo
		number := numbers[old.EpisodeNumber]
		if number == 0 {
			number = old.EpisodeNumber
		}
		newID := int64(400 + old.EpisodeNumber)
		value := strconv.FormatInt(newID, 10)
		targets[strconv.Itoa(300+old.EpisodeNumber)] = value
		inputSeason.Episodes = append(inputSeason.Episodes, model.TVCatalogEpisode{
			TVDBID: newID, Number: number, Title: row.Title, AirDate: old.AirDate,
		})
		name := names[old.EpisodeNumber]
		if name == "" {
			name = row.Title
		}
		viewSeason.Episodes = append(viewSeason.Episodes, tvassemble.Episode{Ref: metadata.Ref{Source: "tvdb", Kind: metadata.Episode, ID: value},
			SeasonNumber: 1, EpisodeNumber: number, Name: name})
	}
	input.Seasons = []model.TVCatalogSeason{inputSeason}
	view.Seasons = []tvassemble.Season{viewSeason}
	series, _, err := tvcatalog.IngestTVSeries(ctx, db, input)
	f.must(err)
	slots := map[int]*ent.ItemSlot{}
	f.must(db.Transact(ctx, func(tx *store.Tx) error {
		for _, target := range inputSeason.Episodes {
			identity, err := metadatarepo.FindIdentity(ctx, tx.Catalog, "tvdb", "episode", strconv.FormatInt(target.TVDBID, 10))
			if err != nil {
				return err
			}
			slot, _, err := tvcatalog.SetTVEpisodeMonitoring(ctx, tx, model.TVMonitoringInput{
				SeriesID: series.ID, EpisodeID: *identity.ItemID, QualityProfileID: f.place.QualityProfileID,
				RootFolderID: rootID, SlotDefinitionID: f.place.SlotDefinitionID, Path: destination, Monitored: true,
			})
			if err != nil {
				return err
			}
			if keepDestinationSlot {
				if err := tx.Catalog.TitleSlot.UpdateOneID(slot.TitleSlotID).SetPackPolicyOverride(map[string]any{"policy": "any"}).Exec(ctx); err != nil {
					return err
				}
				_, err = tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), "UPDATE title_slots SET created_at = ? WHERE id = ?"),
					time.Now().AddDate(-1, 0, 0), slot.TitleSlotID)
				if err != nil {
					return err
				}
			}
			slots[target.Number] = slot
		}
		return nil
	}))
	return func() error {
		from, err := metadatarepo.FindIdentity(ctx, db.Catalog, "tvdb", "series", "101")
		if err != nil {
			return err
		}
		plan, err := tvcatalog.PrepareTVFold(ctx, db, from, view, targets, nil)
		if err != nil {
			return err
		}
		return db.Transact(ctx, func(tx *store.Tx) error { return plan.Apply(ctx, tx, time.Now()) })
	}, slots
}

func requireFoldedPackEvidence(f *tvWorkerFixture) {
	f.Helper()
	ctx, db := f.Context(), f.app.store.Catalog
	format := db.CustomFormat.Create().SetName("Folded pack uploader").SaveX(ctx)
	db.CustomFormatCondition.Create().SetCustomFormatID(format.ID).SetName("Pack crew").SetType("uploader").
		SetPosition(0).SetRequired(true).SetPayload(model.ConditionPayload{Patterns: []string{"^PackCrew$"}}).ExecX(ctx)
	db.ProfileScore.Create().SetQualityProfileID(f.place.QualityProfileID).SetCustomFormatID(format.ID).
		SetDomain("tv").SetScore(10).ExecX(ctx)
	db.QualityProfile.UpdateOneID(f.place.QualityProfileID).SetLanguage("fr").SetMinCfScore(10).ExecX(ctx)
}

func TestTVFoldWakesLanguageHold(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerServices(newTVImportFixture(t, database))
		ctx, db := f.Context(), f.app.store
		setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-1080p", 0)
		db.Catalog.SeriesInfo.UpdateOneID(f.series).SetOriginalLanguage("fra").ExecX(ctx)
		delay := db.Catalog.DelayProfile.Create().SetName("Wait for upgrades").SetUsenetDelaySeconds(3600).SaveX(ctx)
		db.Catalog.QualityProfile.UpdateOneID(f.place.QualityProfileID).SetLanguage("fr").SetDelayProfileID(delay.ID).ExecX(ctx)
		now := time.Now()
		offers := []tv.Candidate{
			tvUpgradeOffer(f, pendinggrab.SourceRss, tvImportRelease, now),
			tvUpgradeOffer(f, pendinggrab.SourceRss, "Harbor.Signal.S01E02.The.French.Window.1080p.WEB-DL", now),
		}
		res, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now, offers...)
		f.must(err)
		if len(res.Held) != len(offers) {
			t.Fatalf("expected both releases to wait before the fold: %+v", res)
		}
		fold, slots := foldedTVTarget(f, nil, map[int]string{2: "The French Window"}, true)
		f.must(fold())
		survivor := slots[2]
		jobs, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds((tv.ResolveArgs{}).Kind()))
		f.must(err)
		for _, job := range jobs.Jobs {
			var args tv.ResolveArgs
			f.must(json.Unmarshal(job.EncodedArgs, &args))
			if args.TitleSlotID == survivor.TitleSlotID && job.ScheduledAt.Before(now.Add(time.Minute)) {
				runTVAutomationJob(f, job.ID, f.app.tvSearch().ResolveWorker())
				for _, offer := range offers {
					wantTVUpgradeRejection(f, offer, evaluate.LanguageNotWanted)
					if db.Catalog.PendingGrab.Query().Where(pendinggrab.ReleaseKeyEQ(offer.Key)).ExistX(ctx) {
						t.Fatal("fold left a rejected candidate held")
					}
				}
				return
			}
		}
		t.Fatal("fold did not wake the hold at the surviving placement")
	})
}

func TestTVPackSubmissionAcrossFoldUsesEvidence(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := newTVPackWorkerFixture(t, database)
		jobID := f.queuePack(ctx)
		fold, _ := foldedTVTarget(f, map[int]int{2: 3}, nil, true)
		requireFoldedPackEvidence(f)
		f.must(fold())
		requirePackSnooze(t, tv.NewPackWorker(f.app.tvPacks).Work(f.workCtx, f.startPack(jobID)))
		row := f.currentPack()
		if !row.Edges.TvPack.OfferSnapshot.IdentityFolded || row.Phase != download.PhaseDownloading || f.count("addfile") != 1 {
			t.Fatalf("folded pack should submit with its saved language and uploader: %s (%s)", row.Phase, row.Detail)
		}
	})
}

func TestTVPackBlockedRetryAcrossFold(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := readyPackFixture(t, database, 2)
		db := f.app.store
		fold, _ := foldedTVTarget(f, map[int]int{2: 3}, nil, true)
		requireFoldedPackEvidence(f)
		before := f.currentPack()
		pinned := before.Edges.TvPack
		importer := tv.NewPackImportWorker(f.app.tvPacks)
		jobID := queueImportPack(t, f.app, ctx, f.pack.ID)
		f.must(importer.Work(f.workCtx, startPackImport(t, db, jobID, f.pack.ID)))
		blocked := f.wantPack(download.PhaseImportBlocked, string(importpipeline.PartialSeason), true)
		if journal, err := tv.ReadPackJournal(ctx, db.Catalog, f.pack.ID); err != nil || len(journal) != 0 {
			t.Fatalf("missing payload should block before creating a journal: %v, %v", journal, err)
		}
		f.must(fold())
		after := f.currentPack()
		if before.ReleaseMetadata == nil || !reflect.DeepEqual(before.ReleaseMetadata, after.ReleaseMetadata) ||
			!reflect.DeepEqual(pinned.OfferSnapshot.Metadata, after.Edges.TvPack.OfferSnapshot.Metadata) {
			t.Fatal("fold changed the pack's saved release evidence")
		}
		placement := db.Catalog.TitleSlot.GetX(ctx, after.Edges.TvPack.TitleSlotID)
		if after.Version <= blocked.Version || after.Edges.TvPack.RootFolderID != pinned.RootFolderID ||
			after.Edges.TvPack.PlacementPath != pinned.PlacementPath || placement.Path == pinned.PlacementPath ||
			placement.RootFolderID == pinned.RootFolderID ||
			!after.Edges.TvPack.OfferSnapshot.IdentityFolded {
			t.Fatalf("fold did not preserve the reservation's destination: %+v", after.Edges.TvPack)
		}
		web := f.http()
		web.expect(f.retryPack(web, blocked.Version, web.owner), http.StatusPreconditionFailed, "precondition_failed")
		web.expect(f.retryPack(web, after.Version, web.owner), http.StatusAccepted, "")
		f.finish("Harbor.Signal.S01E02.mkv")
		runTVAutomationJob(f, f.packRecoveryJobs()[0].ID, tv.NewPackWorker(f.app.tvPacks))
		jobs := f.packRecoveryJobs()
		f.must(importer.Work(f.workCtx, startPackImport(t, db, jobs[0].ID, f.pack.ID)))
		finished := f.currentPack()
		journal, err := tv.ReadPackJournal(ctx, db.Catalog, f.pack.ID)
		f.must(err)
		if finished.Phase != download.PhaseImported || len(journal) != 1 || !journal[0].Cleaned ||
			!strings.HasPrefix(journal[0].LibraryPath, pinned.PlacementPath+"/") ||
			finished.Edges.Targets[0].Outcome != downloadtarget.OutcomeImported {
			t.Fatalf("folded pack did not complete at its pinned path: %+v, %v", finished, journal)
		}
		source := wantDownloadNotice(t, db.Catalog, f.pack.ID, contract.FileImported,
			"Surviving Signal", "Season 1", "Episode 3: Imported")
		wantSeriesRefresh(t, db.Catalog, source, filepath.Join(f.library, pinned.PlacementPath))
		data, err := os.ReadFile(filepath.Join(f.library, filepath.FromSlash(journal[0].LibraryPath)))
		if err != nil || string(data) != tvImportContent || f.count("addfile") != 0 {
			t.Fatalf("retried pack changed its payload or resubmitted: %q, %v", data, err)
		}
	})
}

func TestTVPackJournalDefersFold(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := readyPackFixture(t, database, 2)
		f.finish("Harbor.Signal.S01E02.mkv")
		fold, _ := foldedTVTarget(f, nil, nil, true)
		job := queueImportPack(t, f.app, ctx, f.pack.ID)
		_, journal := f.planPackImport(job)
		f.setJob(job, rivertype.JobStateDiscarded)
		if err := fold(); !errors.Is(err, importing.ErrCatalogueFoldBusy) {
			t.Fatalf("pack with an unfinished V8 journal folded: %v", err)
		}
		if f.currentPack().Edges.TvPack.TitleSlotID != f.place.ID || len(journal) != 1 {
			t.Fatal("blocked fold changed the pack's pinned placement")
		}
		// An unstarted journal belonging to a permanently failed pack has
		// no published effects to recover, and must not block future folds.
		f.app.store.Catalog.Download.UpdateOneID(f.pack.ID).SetPhase(download.PhaseFailed).ExecX(ctx)
		f.must(fold())
	})
}

func TestTVEpisodeUpgradeReservedAcrossFold(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVWorkerServices(newTVImportFixture(t, database))
		ctx, catalog := t.Context(), f.app.store.Catalog
		setEpisodeUpgradeProfile(f.tvImportFixture, "WEBDL-1080p", 0)
		old := f.seedEpisodeFile("Season 1/"+tvUpgradeBaseline+".mkv", "WEBDL-720p")
		now := time.Now()
		offer := tvUpgradeOffer(f, pendinggrab.SourceRss, tvImportRelease+"-FOLD", now)
		catalog.ItemSlot.UpdateOneID(f.slot.ID).SetSearchHold(true).ExecX(ctx)
		held, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now, offer)
		f.must(err)
		if len(held.Grabbed) != 0 || catalog.Download.Query().ExistX(ctx) {
			t.Fatalf("a held episode was upgraded automatically: %+v", held)
		}
		catalog.ItemSlot.UpdateOneID(f.slot.ID).SetSearchHold(false).ExecX(ctx)
		offer.Release.Attributes = map[string]string{"language": "fra", "uploader": "FoldCrew"}
		res, err := offerEpisodeUpgrade(f, ctx, grabdecision.SourceRss, now, offer)
		f.must(err)
		if len(res.Grabbed) != 1 {
			t.Fatalf("expected the upgrade to be reserved before the fold: %+v", res)
		}
		f.row = catalog.Download.Query().OnlyX(ctx)
		fold, slots := foldedTVTarget(f, nil, nil, false)
		const otherPath = "shows/surviving-placement/existing-1080p.mkv"
		otherFull := filepath.Join(f.library, otherPath)
		f.must(os.MkdirAll(filepath.Dir(otherFull), 0700))
		f.must(os.WriteFile(otherFull, []byte("keep this copy"), 0600))
		other := catalog.CatalogFile.Create().SetRootFolderID(f.place.RootFolderID).SetPath(otherPath).
			SetTitleSlotID(slots[2].TitleSlotID).SetSizeBytes(int64(len("keep this copy"))).SetQuality("WEBDL-1080p").SaveX(ctx)
		catalog.CatalogFileLink.Create().SetFileID(other.ID).SetItemSlotID(slots[2].ID).ExecX(ctx)
		f.must(fold())
		if current := catalog.Download.GetX(ctx, f.row.ID); f.row.ReleaseMetadata == nil || !reflect.DeepEqual(current.ReleaseMetadata, f.row.ReleaseMetadata) {
			t.Fatal("fold changed the episode download's saved release evidence")
		}
		keptSlot, err := downloadrow.DownloadItemSlot(ctx, catalog, f.row.ID)
		f.must(err)
		if keptSlot != f.slot.ID || catalog.CatalogFile.GetX(ctx, other.ID).TitleSlotID != nil ||
			catalog.CatalogFile.GetX(ctx, old.ID).QueryLinks().CountX(ctx) != 1 {
			t.Fatal("fold left the upgrade attached to the wrong incumbent")
		}
		runTVAutomationJob(f, queuedTVAutomationJob(f, workflow.Args{}.Kind(), workflow.TVSubmitAction), &worker{app: f.app})
		f.finish(tvImportFile)
		f.run(workflow.TVObserveAction)
		owner := httpapi.WithPrincipal(ctx, access.Principal{UserID: "fixture-owner", Grants: []string{"*"}})
		if err := f.app.DeleteLibraryFile(owner, old.ID, false); !errors.Is(err, importing.ErrFileImporting) {
			t.Fatalf("deletion did not wait for the upgrade: %v", err)
		}
		if _, err := os.Stat(filepath.Join(f.library, old.Path)); err != nil ||
			catalog.CatalogFile.GetX(ctx, old.ID).QueryLinks().CountX(ctx) != 1 {
			t.Fatalf("refused deletion changed the upgrade incumbent: %v", err)
		}
		f.run(workflow.TVImportAction)
		f.want(download.PhaseImported, "library_file_recorded")
		if _, err := catalog.CatalogFile.Get(ctx, old.ID); !ent.IsNotFound(err) {
			t.Fatalf("the upgrade did not retire the linked incumbent: %v", err)
		}
		if copy, err := os.ReadFile(otherFull); err != nil || string(copy) != "keep this copy" ||
			catalog.CatalogFile.GetX(ctx, other.ID).QueryLinks().CountX(ctx) != 0 {
			t.Fatalf("the upgrade touched the unmapped media: %q, %v", copy, err)
		}
	})
}

func TestTVDailyReservedDownloadSurvivesRenumberingAndTombstone(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		date := "2021-01-10"
		f := newTVImportFixture(t, database, model.TVCatalogEpisode{TVDBID: 303, Number: 3, Title: "Removed", AirDate: &date})
		ctx, db := t.Context(), f.app.store
		db.Catalog.Title.UpdateOneID(f.place.TitleID).SetSeriesType(title.SeriesTypeDaily).ExecX(ctx)
		retired, err := db.TVEpisodeByTVDBID(ctx, 303)
		f.must(err)
		db.Catalog.Intent.Create().SetOrigin("user_request").SetStatus("approved").SetItemID(retired.ID).
			SetTargetKey(model.ItemTargetKey(retired.ID)).SetSlotDefinitionID(f.slot.SlotDefinitionID).ExecX(ctx)

		const release = "Harbor.Signal.2021.01.10.1080p.WEB-DL"
		now := time.Now()
		hold := db.Catalog.PendingGrab.Create().SetItemID(f.slot.ItemID).SetSlot(f.slot.SlotDefinitionID).
			SetTitle(release).SetReleaseKey("daily-hold").SetIndexerID("fixture").SetRelease(model.IndexerRelease{}).
			SetSource(pendinggrab.SourceRss).SetReason(pendinggrab.ReasonDelay).SetFirstSeenAt(now).SetWindowStart(now).SetDueAt(now).
			SetTitleSlotID(f.place.ID).SetSeasonID(f.info.SeasonID).SetItemSlotIds([]int64{f.slot.ID}).SaveX(ctx)
		row, storage := f.download(release, release+".mkv")
		payload, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, storage)
		f.must(err)
		input := model.TVCatalogSeries{TVDBID: 101, Title: "Harbor Signal", FetchStartedAt: time.Now(),
			Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
			Seasons: []model.TVCatalogSeason{{TVDBID: 201, Number: 1}, {TVDBID: 202, Number: 2, Episodes: []model.TVCatalogEpisode{
				{TVDBID: 302, Number: 5, Title: "Low Tide", AirDate: &date},
			}}}}
		verdicts, err := tvcatalog.PrepareTVChildVerdicts(ctx, db, f.series, input, tvFoldTargets{"303": ""})
		f.must(err)
		_, err = tvcatalog.RefreshTVSeriesWithVerdicts(ctx, db, input, verdicts)
		f.must(err)
		if gone := db.Catalog.EpisodeInfo.GetX(ctx, retired.ID); !gone.ProviderDeleted {
			t.Fatal("expected the same-date episode to remain as a tombstone")
		}
		current := db.Catalog.EpisodeInfo.GetX(ctx, f.slot.ItemID)
		if moved := db.Catalog.PendingGrab.GetX(ctx, hold.ID); moved.SeasonID == nil || *moved.SeasonID != current.SeasonID ||
			current.SeasonID == f.info.SeasonID {
			t.Fatalf("dated hold did not follow the episode to its new season: %+v", moved)
		}
		plan, err := f.plan(payload)
		f.must(err)
		if slot, err := downloadrow.DownloadItemSlot(ctx, db.Catalog, row.ID); err != nil || slot != f.slot.ID ||
			!strings.Contains(plan.LibraryPath, date) || current.EpisodeNumber != 5 {
			t.Fatalf("dated payload lost its original episode after renumbering: %+v, %d, %v", plan, slot, err)
		}
	})
}
