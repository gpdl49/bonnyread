package app

import (
	"encoding/json"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"slices"
	"strconv"
	"testing"
	"time"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

func wantAvailabilityNotices(t *testing.T, catalog *ent.Client, id int64, owner string, count int) {
	t.Helper()
	requestID := strconv.FormatInt(id, 10)
	got := 0
	for _, row := range catalog.Event.Query().Where(event.TypeEQ(contract.RequestAvailable)).AllX(t.Context()) {
		var source contract.Source
		if err := json.Unmarshal(row.Data, &source); err != nil {
			t.Fatal(err)
		}
		if source.Subject.ID != requestID {
			continue
		}
		var data contract.RequestAvailabilityData
		if err := json.Unmarshal(source.Data, &data); err != nil {
			t.Fatal(err)
		}
		if source.OwnerID != owner || source.Subject.Kind != "request" ||
			data.RequestID != requestID || data.Status != "complete" || data.SlotID != source.Subject.Slot {
			t.Fatalf("request %s availability source = %+v and data = %+v", requestID, source, data)
		}
		got++
	}
	if got != count {
		t.Fatalf("request %s has %d availability notices, want %d", requestID, got, count)
	}
}

func wantAvailabilityTransitions(t *testing.T, catalog *ent.Client, id int64, want ...wanted.Status) {
	t.Helper()
	var got []wanted.Status
	for _, row := range catalog.Event.Query().Where(event.TypeEQ("request.availability_changed")).Order(event.ByID()).AllX(t.Context()) {
		var change requestpolicy.AvailabilityChanged
		if err := json.Unmarshal(row.Data, &change); err != nil {
			t.Fatal(err)
		}
		if change.Intent == strconv.FormatInt(id, 10) {
			got = append(got, change.New)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("request %d changed to %v, want %v", id, got, want)
	}
}

func TestRequestedTVAvailability(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		ctx := t.Context()
		h := newFulfilHarness(t, db)
		series := h.ingest()
		catalog := h.catalog()
		catalog.Item.Update().Where(item.ContainerIDIn(series[1:]...)).SetReleaseAt(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)).ExecX(ctx)
		season := h.request(series[1])
		whole := catalog.Intent.Create().SetOrigin(intent.OriginUserRequest).SetStatus(intent.StatusApproved).
			SetEntityID(series[0]).SetTargetKey(model.EntityTargetKey(series[0])).SetSlotDefinitionID(tv.MonitoringSlotID).
			SetRequestedBy("mod").SetAvailabilityNotified(false).SaveX(ctx).ID
		_, err := h.approveAs(h.mod, season, "approve-availability")
		h.must(err)
		placement := catalog.TitleSlot.Query().Where(titleslot.HasTitleWith(title.EntityIDEQ(series[0]))).OnlyX(ctx)
		episodes := func(seasonID int64) []int64 {
			return catalog.Item.Query().Where(item.ContainerIDEQ(seasonID)).Order(item.ByID()).IDsX(ctx)
		}
		record := func(episodeID int64) error {
			return h.core.store.Transact(ctx, func(tx *store.Tx) error {
				_, err := tvcatalog.RecordTVFileInPlace(ctx, tx, tvcatalog.TVFileInput{
					RootID: placement.RootFolderID, TitleSlotID: placement.ID, EpisodeIDs: []int64{episodeID},
					Path: fmt.Sprintf("fixture/%d.mkv", episodeID), SizeBytes: 100, Source: catalogfile.SourceLibraryImport,
				})
				return err
			})
		}

		specials, err := h.core.store.CreateTVSeason(ctx, store.TVSeasonInput{SeriesID: series[0], TVDBID: 99990, Number: 0, Title: "Specials"})
		h.must(err)
		special, err := h.core.store.CreateTVEpisode(ctx, store.TVEpisodeInput{
			SeasonID: specials.ID, TVDBID: 99989, Title: "Special", EpisodeNumber: 1,
		})
		h.must(err)
		catalog.User.Create().SetID("specials").SetKind("human").SetUsername("specials").
			SetUsernameFolded("specials").SetRole("member").SaveX(ctx)
		withSpecials := catalog.Intent.Create().SetOrigin(intent.OriginUserRequest).SetStatus(intent.StatusApproved).
			SetEntityID(series[0]).SetTargetKey(model.EntityTargetKey(series[0])).SetSlotDefinitionID(tv.MonitoringSlotID).
			SetRequestedBy("specials").SetIncludeSpecials(true).SetAvailabilityNotified(false).SaveX(ctx).ID

		s1 := episodes(series[1])
		h.must(record(s1[0]))
		wantAvailabilityNotices(t, catalog, season, "alice", 0)
		h.must(record(s1[1]))
		wantAvailabilityNotices(t, catalog, season, "alice", 1)
		wantAvailabilityNotices(t, catalog, whole, "mod", 0)
		wantAvailabilityTransitions(t, catalog, season, wanted.StatusPartial, wanted.StatusComplete)

		// These two imports race from different transactions. Only the last
		// commit completes the series.
		s2 := episodes(series[2])
		start := make(chan struct{})
		done := make(chan error, len(s2))
		for _, episodeID := range s2 {
			go func() {
				<-start
				done <- record(episodeID)
			}()
		}
		close(start)
		for range s2 {
			h.must(<-done)
		}
		wantAvailabilityTransitions(t, catalog, whole, wanted.StatusPartial, wanted.StatusComplete)
		wantAvailabilityNotices(t, catalog, whole, "mod", 1)
		wantAvailabilityNotices(t, catalog, season, "alice", 1)

		wantAvailabilityNotices(t, catalog, withSpecials, "specials", 0)
		h.must(record(special.ID))
		wantAvailabilityNotices(t, catalog, withSpecials, "specials", 1)
		wantAvailabilityTransitions(t, catalog, whole, wanted.StatusPartial, wanted.StatusComplete)

		// An added member holds back the series, even without a release date.
		later, err := h.core.store.CreateTVEpisode(ctx, store.TVEpisodeInput{
			SeasonID: series[2], TVDBID: 99991, Title: "Next", EpisodeNumber: 3,
		})
		h.must(err)
		wantAvailabilityTransitions(t, catalog, whole, wanted.StatusPartial, wanted.StatusComplete, wanted.StatusCaughtUp)
		h.must(record(later.ID))
		wantAvailabilityNotices(t, catalog, whole, "mod", 1)
		wantAvailabilityTransitions(t, catalog, whole, wanted.StatusPartial, wanted.StatusComplete, wanted.StatusCaughtUp, wanted.StatusComplete)
		wantAvailabilityTransitions(t, catalog, season, wanted.StatusPartial, wanted.StatusComplete)
	})
}

func TestRequestedMovieAvailability(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		ctx := t.Context()
		h := newFulfilHarness(t, db)
		var movie *catalogrow.Movie
		h.must(h.core.store.Transact(ctx, func(tx *store.Tx) (err error) {
			movie, err = moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: "Fixture", Year: 2020, Slot: "1080p"})
			return err
		}))
		catalog := h.catalog()
		placement := catalog.TitleSlot.GetX(ctx, movie.TitleSlotID)
		request := catalog.Intent.Create().SetOrigin(intent.OriginUserRequest).SetStatus(intent.StatusApproved).
			SetItemID(movie.ID).SetTargetKey(model.ItemTargetKey(movie.ID)).SetSlotDefinitionID(placement.SlotDefinitionID).
			SetRequestedBy("alice").SetAvailabilityNotified(false).SaveX(ctx).ID
		var fileID int64
		write := func(remove, add bool, path string) {
			t.Helper()
			h.must(h.core.store.Transact(ctx, func(tx *store.Tx) error {
				if remove {
					if err := tx.Catalog.CatalogFile.DeleteOneID(fileID).Exec(ctx); err != nil {
						return err
					}
				}
				if add {
					file, err := moviecatalog.AddMovieFile(ctx, tx, movie.ID, moviecatalog.MovieFileInput{
						RootID: placement.RootFolderID, Path: path, SizeBytes: 100, Source: catalogfile.SourceImport,
					})
					if err != nil {
						return err
					}
					fileID = file.ID
				}
				_, err := moviecatalog.MovieFilesChanged(ctx, tx, movie.ID)
				return err
			}))
		}
		write(false, true, "fixture/first.mkv")
		wantAvailabilityNotices(t, catalog, request, "alice", 1)
		write(true, true, "fixture/upgrade.mkv")
		wantAvailabilityTransitions(t, catalog, request, wanted.StatusComplete)
		write(true, false, "")
		write(false, true, "fixture/return.mkv")
		wantAvailabilityTransitions(t, catalog, request, wanted.StatusComplete, wanted.StatusNone, wanted.StatusComplete)
		wantAvailabilityNotices(t, catalog, request, "alice", 1)
	})
}

func TestRequestedAvailabilityImportJobReplay(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		f, _, _ := journaledTVFixture(t, db)
		ctx, catalog := t.Context(), f.app.store.Catalog
		catalog.User.Create().SetID("requester").SetKind("human").SetUsername("requester").
			SetUsernameFolded("requester").SetRole("member").SaveX(ctx)
		request := catalog.Intent.Create().SetOrigin(intent.OriginUserRequest).SetStatus(intent.StatusApproved).
			SetEntityID(f.series).SetTargetKey(model.EntityTargetKey(f.series)).SetSlotDefinitionID(tv.MonitoringSlotID).
			SetRequestedBy("requester").SetAvailabilityNotified(false).SaveX(ctx).ID
		f.run(workflow.TVImportAction)
		f.want(download.PhaseImported, "library_file_recorded")
		f.run(workflow.TVImportAction)
		wantAvailabilityNotices(t, catalog, request, "requester", 1)
		wantAvailabilityTransitions(t, catalog, request, wanted.StatusComplete)
	})
}

// The migration leaves NULL on pre-upgrade rows. A real application startup
// marks complete requests before serving and leaves incomplete requests eligible.
func TestRequestAvailabilityUpgradeBackfill(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		ctx := t.Context()
		h := newFulfilHarness(t, db)
		series := h.ingest()
		catalog := h.catalog()
		catalog.Item.Update().Where(item.ContainerIDEQ(series[1])).
			SetReleaseAt(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)).ExecX(ctx)
		episodeID := catalog.Item.Query().Where(item.ContainerIDEQ(series[1])).Order(item.ByID()).FirstIDX(ctx)
		request := h.request(series[1])
		_, err := h.approveAs(h.mod, request, "approve-before-upgrade")
		h.must(err)
		catalog.ItemSlot.Update().Where(itemslot.HasItemWith(item.ContainerIDEQ(series[1]))).
			SetCoverage(itemslot.CoverageComplete).ExecX(ctx)
		catalog.Intent.UpdateOneID(request).ClearAvailabilityNotified().ExecX(ctx)
		pending := h.request(series[2])
		catalog.Intent.UpdateOneID(pending).ClearAvailabilityNotified().ExecX(ctx)
		wantAvailabilityNotices(t, catalog, request, "alice", 0)

		h.reopen()
		catalog = h.catalog()
		if mark := catalog.Intent.GetX(ctx, request).AvailabilityNotified; mark == nil || !*mark {
			t.Fatal("startup did not mark the pre-upgrade complete request")
		}
		if mark := catalog.Intent.GetX(ctx, pending).AvailabilityNotified; mark == nil || *mark {
			t.Fatal("startup consumed an incomplete request's opportunity to notify")
		}
		slot := catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(episodeID)).OnlyX(ctx)
		placement := catalog.TitleSlot.GetX(ctx, slot.TitleSlotID)
		h.must(h.core.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := tvcatalog.RefreshTVCoverage(ctx, tx, slot.ID)
			return err
		}))
		h.must(h.core.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := tvcatalog.RecordTVFileInPlace(ctx, tx, tvcatalog.TVFileInput{
				RootID: placement.RootFolderID, TitleSlotID: placement.ID, EpisodeIDs: []int64{episodeID},
				Path: "fixture/restored.mkv", SizeBytes: 100, Source: catalogfile.SourceLibraryImport,
			})
			return err
		}))
		wantAvailabilityNotices(t, catalog, request, "alice", 0)
		wantAvailabilityTransitions(t, catalog, request, wanted.StatusPartial, wanted.StatusComplete)
	})
}

func TestRequestedAvailabilityPackImport(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		f, ctx := readyPackFixture(t, db, 4)
		f.finish(packShared)
		f.finish(packLast)
		catalog := f.app.store.Catalog
		// The pack fixture inserts an incumbent link directly. Derive its
		// coverage before adding the request, as a library scan would.
		incumbent := catalog.CatalogFileLink.Query().OnlyX(ctx)
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := tvcatalog.RefreshTVCoverage(ctx, tx, incumbent.ItemSlotID)
			return err
		}))
		catalog.User.Create().SetID("requester").SetKind("human").SetUsername("requester").
			SetUsernameFolded("requester").SetRole("member").SaveX(ctx)
		request := catalog.Intent.Create().SetOrigin(intent.OriginUserRequest).SetStatus(intent.StatusApproved).
			SetEntityID(f.series).SetTargetKey(model.EntityTargetKey(f.series)).SetSlotDefinitionID(tv.MonitoringSlotID).
			SetRequestedBy("requester").SetAvailabilityNotified(false).SaveX(ctx).ID
		job := queueImportPack(t, f.app, ctx, f.pack.ID)
		work, journal := f.planPackImport(job)
		if len(journal) != 2 {
			t.Fatalf("expected two placements, got %d", len(journal))
		}
		f.must(work.Apply(f.workCtx, journal[0].ID, false))
		f.must(work.Apply(f.workCtx, journal[0].ID, true))
		wantAvailabilityNotices(t, catalog, request, "requester", 0)
		f.must(work.Apply(f.workCtx, journal[1].ID, false))
		f.must(work.Apply(f.workCtx, journal[1].ID, true))
		f.must(work.Complete(f.workCtx))
		wantAvailabilityNotices(t, catalog, request, "requester", 1)
		wantAvailabilityTransitions(t, catalog, request, wanted.StatusComplete)
	})
}
