package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
)

func TestExecuteTVRequestPlan(t *testing.T) {
	checkPlatformEngines(t, testExecuteTVRequestPlan)
}

func testExecuteTVRequestPlan(t *testing.T, config store.DatabaseConfig) {
	ctx := t.Context()
	f := newTVImportFixture(t, config)
	db := f.app.store
	c := db.Catalog
	series, _, err := tvcatalog.IngestTVSeries(ctx, db, model.TVCatalogSeries{TVDBID: 510, Title: "A New Series", Seasons: []model.TVCatalogSeason{
		{TVDBID: 511, Number: 0, Episodes: []model.TVCatalogEpisode{{TVDBID: 600, Number: 1}}},
		{TVDBID: 512, Number: 1, Episodes: []model.TVCatalogEpisode{{TVDBID: 601, Number: 1}, {TVDBID: 602, Number: 2}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	opts := tv.RequestExecutionOptions{Preset: "all", SearchOnFulfil: true, SearchOnAddForNewFollows: false, AuthorizedRootID: tv.MonitoringRootID}
	build := func(actor string, target int64) (request.Intent, *tv.RequestPlan) {
		t.Helper()
		intent, err := request.New(actor, request.Scope{EntityID: target, Kind: "tv", SlotID: tv.MonitoringSlotID, IncludeSpecials: true})
		if err != nil {
			t.Fatal(err)
		}
		var plan *tv.RequestPlan
		err = db.Transact(ctx, func(tx *store.Tx) error {
			var err error
			plan, err = tv.PlanRequest(ctx, tx, intent, opts.Preset, opts.SearchOnFulfil)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return intent, plan
	}
	intent, plan := build("alice", series.ID)
	execute := func(i request.Intent, p *tv.RequestPlan, o tv.RequestExecutionOptions) ([]tv.RequestSearchTarget, error) {
		var targets []tv.RequestSearchTarget
		err := db.Transact(ctx, func(tx *store.Tx) error {
			var err error
			targets, err = tv.ExecuteRequestPlan(ctx, tx, i, p, o, inspectTVRoot)
			return err
		})
		return targets, err
	}
	changeCount := func() int { return c.Event.Query().Where(event.TypeEQ("item_slot.monitoring_changed")).CountX(ctx) }
	before := changeCount()
	expectOriginal := func(follows int) {
		t.Helper()
		if c.Title.Query().CountX(ctx) != 1 || c.TitleSlot.Query().CountX(ctx) != 1 || c.Follow.Query().CountX(ctx) != follows || c.ItemSlot.Query().CountX(ctx) != 1 || changeCount() != before {
			t.Fatal("failed plan left library effects")
		}
	}
	reject := func(i request.Intent, p *tv.RequestPlan, o tv.RequestExecutionOptions) {
		t.Helper()
		if targets, err := execute(i, p, o); err == nil || len(targets) > 0 {
			t.Fatalf("accepted invalid plan: %+v %v", targets, err)
		}
		expectOriginal(0)
	}
	forged := *plan
	forged.Seasons = []tv.SeasonPlan{plan.Seasons[1], plan.Seasons[0]}
	reject(intent, &forged, opts)
	forged.Seasons = []tv.SeasonPlan{plan.Seasons[0], {SeasonID: plan.Seasons[1].SeasonID, EpisodeIDs: []int64{f.info.ID}}}
	reject(intent, &forged, opts)
	wrongRoot := opts
	wrongRoot.AuthorizedRootID = "another-library"
	reject(intent, plan, wrongRoot)
	if err := os.Rename(f.library, f.library+"-offline"); err != nil {
		t.Fatal(err)
	}
	reject(intent, plan, opts)
	if err := os.Rename(f.library+"-offline", f.library); err != nil {
		t.Fatal(err)
	}
	last := plan.Seasons[1]
	ep := last.EpisodeIDs[0]
	c.EpisodeInfo.UpdateOneID(ep).SetEpisodeNumber(3).SaveX(ctx)
	reject(intent, plan, opts)
	c.EpisodeInfo.UpdateOneID(ep).SetEpisodeNumber(1).SaveX(ctx)

	// Force a conflict on the last season after the executor has created
	// a placement, the series Follow, and the first monitored episode.
	existing := c.Follow.Create().SetEntityID(last.SeasonID).SetSlotDefinitionID(plan.SlotID).SetAdmission("all").SetMonitor("none").SetSearchOnAdd(true).SaveX(ctx)
	if targets, err := execute(intent, plan, opts); !errors.Is(err, catalogrow.ErrTVFollowConflict) || targets != nil {
		t.Fatalf("expected policy conflict: %+v %v", targets, err)
	}
	expectOriginal(1)
	if c.Follow.GetX(ctx, existing.ID).Monitor != "none" {
		t.Fatal("conflicting Follow overwritten")
	}
	// A separately edited, compatible Follow retains its search policy.
	existing = existing.Update().SetMonitor("all").SaveX(ctx)
	targets, err := execute(intent, plan, opts)
	if err != nil || len(targets) != 3 {
		t.Fatalf("execute: %+v %v", targets, err)
	}
	for i, id := range []int64{plan.Seasons[0].EpisodeIDs[0], ep, last.EpisodeIDs[1]} {
		slot := c.ItemSlot.GetX(ctx, targets[i].ItemSlotID)
		if !slot.Monitored || slot.ItemID != id {
			t.Fatalf("wrong search candidate: %+v", slot)
		}
		placement := c.TitleSlot.GetX(ctx, slot.TitleSlotID)
		if placement.RootFolderID != tv.MonitoringRootID || placement.QualityProfileID != f.place.QualityProfileID || placement.Path != "tvdb-510" || !c.Title.GetX(ctx, placement.TitleID).IncludeSpecials {
			t.Fatalf("wrong placement: %+v", placement)
		}
	}
	if changeCount() != before+3 || c.Follow.Query().CountX(ctx) != 3 || !c.Follow.GetX(ctx, existing.ID).SearchOnAdd || !c.Follow.GetX(ctx, existing.ID).UpdatedAt.Equal(existing.UpdatedAt) {
		t.Fatal("unexpected monitoring/Follow effects")
	}
	initial := c.ItemSlot.GetX(ctx, targets[1].ItemSlotID)
	placement := c.TitleSlot.GetX(ctx, initial.TitleSlotID)
	c.TitleSlot.UpdateOneID(placement.ID).SetQualityProfileID(9223372036854775807).SaveX(ctx)
	if _, err := execute(intent, plan, opts); !errors.Is(err, model.ErrTVMonitoringProfileUnavailable) {
		t.Fatalf("invalid persisted profile: %v", err)
	}
	c.TitleSlot.UpdateOneID(placement.ID).SetQualityProfileID(placement.QualityProfileID).SaveX(ctx)
	again, err := execute(intent, plan, opts)
	if err != nil || !reflect.DeepEqual(again, targets) {
		t.Fatalf("repeat: %+v %v", again, err)
	}
	overlap, subset := build("bob", last.SeasonID)
	second, err := execute(overlap, subset, opts)
	if err != nil || !reflect.DeepEqual(second, targets[1:]) {
		t.Fatalf("overlap: %+v %v", second, err)
	}
	opts.SearchOnFulfil = false
	noSearch, quietPlan := build("carol", last.SeasonID)
	if targets, err := execute(noSearch, quietPlan, opts); err != nil || len(targets) != 0 {
		t.Fatalf("search disabled: %+v %v", targets, err)
	}
	if c.ItemSlot.GetX(ctx, initial.ID).Version != initial.Version || changeCount() != before+3 || c.Follow.Query().CountX(ctx) != 3 || c.ItemSlot.Query().CountX(ctx) != 4 || c.TVSearch.Query().CountX(ctx) != 0 || c.Download.Query().CountX(ctx) != 0 {
		t.Fatal("repeat or overlap duplicated effects")
	}
}
