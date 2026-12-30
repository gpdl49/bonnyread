package app

import (
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"reflect"
	"testing"

	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

func TestTVRequestPlan(t *testing.T) {
	checkPlatformEngines(t, testTVRequestPlan)
}

func testTVRequestPlan(t *testing.T, config store.DatabaseConfig) {
	ctx := t.Context()
	f := newTVImportFixture(t, config)
	db := f.app.store
	c := db.Catalog
	series, _, err := tvcatalog.IngestTVSeries(ctx, db, model.TVCatalogSeries{TVDBID: 902, Title: "Synthetic",
		Seasons: []model.TVCatalogSeason{
			{TVDBID: 42, Number: 2},
			{TVDBID: 40, Number: 0, Episodes: []model.TVCatalogEpisode{{TVDBID: 930, Number: 1}}},
			{TVDBID: 41, Number: 1, Episodes: []model.TVCatalogEpisode{{TVDBID: 932, Number: 2}, {TVDBID: 931, Number: 1}}},
		}})
	if err != nil {
		t.Fatal(err)
	}
	seasons := c.Entity.Query().Where(entity.ParentIDEQ(series.ID)).Order(entity.ByNumber()).AllX(ctx)
	episode := func(providerID int64) int64 {
		t.Helper()
		row, err := db.TVEpisodeByTVDBID(ctx, providerID)
		if err != nil {
			t.Fatal(err)
		}
		return row.ID
	}
	special := tvSeasonPlan{SeasonID: seasons[0].ID, EpisodeIDs: []int64{episode(930)}}
	first := tvSeasonPlan{SeasonID: seasons[1].ID, EpisodeIDs: []int64{episode(931), episode(932)}}
	second := tvSeasonPlan{SeasonID: seasons[2].ID}

	makePlan := func(target int64, children []int64, specials bool, preset string, search bool) (*tvRequestPlan, error) {
		t.Helper()
		intent, err := request.New("requester", request.Scope{EntityID: target, Kind: "tv", SlotID: tvMonitoringSlotID, ChildEntityIDs: children, IncludeSpecials: specials})
		if err != nil {
			t.Fatal(err)
		}
		var plan *tvRequestPlan
		err = db.Transact(ctx, func(tx *store.Tx) error {
			var err error
			plan, err = planTVRequest(ctx, tx, intent, preset, search)
			return err
		})
		return plan, err
	}
	for _, tc := range []struct {
		name                           string
		target                         int64
		children                       []int64
		specials, search, followSeries bool
		want                           []tvSeasonPlan
	}{
		{"whole", series.ID, nil, false, false, true, []tvSeasonPlan{first, second}},
		{"whole with specials", series.ID, nil, true, true, true, []tvSeasonPlan{special, first, second}},
		{"subset", series.ID, []int64{second.SeasonID, first.SeasonID}, true, false, false, []tvSeasonPlan{first, second}},
		{"season", first.SeasonID, nil, false, true, false, []tvSeasonPlan{first}},
		{"special season", special.SeasonID, nil, true, false, false, []tvSeasonPlan{special}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := makePlan(tc.target, tc.children, tc.specials, "all", tc.search)
			if err != nil {
				t.Fatal(err)
			}
			want := tvRequestPlan{RequestedBy: "requester", SeriesID: series.ID, SlotID: tvMonitoringSlotID, Preset: "all", SearchOnFulfil: tc.search, IncludeSpecials: tc.specials, FollowSeries: tc.followSeries, Seasons: tc.want}
			if !reflect.DeepEqual(*plan, want) {
				t.Fatalf("got %+v, want %+v", plan, want)
			}
		})
	}
	reject := func(target int64, children []int64, preset string) {
		t.Helper()
		if plan, err := makePlan(target, children, false, preset, false); err == nil || plan != nil {
			t.Fatalf("unexpected plan %+v, error %v", plan, err)
		}
	}
	reject(series.ID, []int64{f.info.SeasonID}, "all")
	reject(series.ID, []int64{special.SeasonID}, "all")
	reject(first.SeasonID, []int64{second.SeasonID}, "all")
	reject(series.ID, nil, "")
	reject(series.ID, nil, "missing")
	c.SeriesInfo.UpdateOneID(series.ID).SetSuggestedSeriesType("daily").SaveX(ctx)
	reject(series.ID, nil, "all")
	c.SeriesInfo.UpdateOneID(series.ID).SetSuggestedSeriesType("standard").SaveX(ctx)
	c.Entity.UpdateOneID(series.ID).SetCatalogState("stub").SaveX(ctx)
	reject(first.SeasonID, nil, "all")
	c.Entity.UpdateOneID(series.ID).SetCatalogState("complete").SaveX(ctx)
	// EpisodeInfo and the item container disagree on membership. Neither
	// of the candidate seasons may receive this episode.
	c.Item.UpdateOneID(first.EpisodeIDs[1]).SetContainerID(second.SeasonID).SaveX(ctx)
	reject(first.SeasonID, nil, "all")
	reject(second.SeasonID, nil, "all")
	c.Item.UpdateOneID(first.EpisodeIDs[1]).SetContainerID(first.SeasonID).SaveX(ctx)
	c.Item.UpdateOneID(first.EpisodeIDs[0]).SetCatalogState("stub").SaveX(ctx)
	reject(series.ID, nil, "all")
	if c.Title.Query().CountX(ctx) != 1 || c.TitleSlot.Query().CountX(ctx) != 1 || c.ItemSlot.Query().CountX(ctx) != 1 || c.TVSearch.Query().CountX(ctx) != 0 || c.Intent.Query().Where(intent.OriginEQ(intent.OriginUserRequest)).CountX(ctx) != 0 {
		t.Fatal("planning changed library or request state")
	}
}
