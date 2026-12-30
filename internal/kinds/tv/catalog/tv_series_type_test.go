package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"fmt"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

// season returns an invented season with count episodes dated from firstAired.
func heuristicSeason(number, count int, firstAired string) model.TVCatalogSeason {
	season := model.TVCatalogSeason{TVDBID: int64(number) + 1, Number: number}
	for n := 1; n <= count; n++ {
		episode := model.TVCatalogEpisode{TVDBID: int64(number*1000 + n), Number: n}
		if firstAired != "" {
			date := firstAired
			episode.AirDate = &date
		}
		season.Episodes = append(season.Episodes, episode)
	}
	return season
}

func TestSuggestTVSeriesType(t *testing.T) {
	for _, test := range []struct {
		name    string
		seasons []model.TVCatalogSeason
		daily   bool
	}{
		{"year seasons with a large one", []model.TVCatalogSeason{heuristicSeason(2025, 101, "2025-01-01"), heuristicSeason(2026, 3, "2026-01-01")}, true},
		{"undated large year season", []model.TVCatalogSeason{heuristicSeason(2025, 101, "")}, true},
		{"specials are ignored", []model.TVCatalogSeason{heuristicSeason(0, 2, "2025-03-01"), heuristicSeason(2025, 150, "2025-01-02")}, true},
		{"exactly 100 episodes", []model.TVCatalogSeason{heuristicSeason(2025, 100, "2025-01-01")}, false},
		{"numbered seasons", []model.TVCatalogSeason{heuristicSeason(1, 200, "2025-01-01")}, false},
		{"one numbered season among years", []model.TVCatalogSeason{heuristicSeason(1, 10, "2024-01-01"), heuristicSeason(2025, 150, "2025-01-01")}, false},
		{"number is not the air year", []model.TVCatalogSeason{heuristicSeason(2025, 150, "2019-05-01")}, false},
		{"implausible year", []model.TVCatalogSeason{heuristicSeason(1899, 150, "")}, false},
		{"only specials", []model.TVCatalogSeason{heuristicSeason(0, 150, "2025-01-01")}, false},
		{"no seasons", nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := SuggestTVSeriesType(test.seasons)
			want := TVSeriesTypeSuggestion{Type: seriesinfo.SuggestedSeriesTypeStandard}
			if test.daily {
				origin := seriesinfo.SuggestedSeriesTypeOriginDailyHeuristic
				want = TVSeriesTypeSuggestion{Type: seriesinfo.SuggestedSeriesTypeDaily, Origin: &origin}
			}
			if got.Type != want.Type || !equalPtr(got.Origin, want.Origin) {
				t.Fatalf("got %s (%v), want %s (%v)", got.Type, got.Origin, want.Type, want.Origin)
			}
		})
	}
}

// TestNewTVTitleNeedsExplicitType checks that only an explicit choice selects
// a non-standard series type, through both ways a Title is created.
func TestNewTVTitleNeedsExplicitType(t *testing.T) {
	ctx := t.Context()
	db := openTVTestStore(t)
	for i, choice := range []*title.SeriesType{nil, new(title.SeriesTypeDaily), new(title.SeriesTypeAnime), new(title.SeriesTypeStandard)} {
		series := createTVTestSeries(t, db, int64(700+i)) // Suggested daily.
		show, err := db.CreateTVTitle(ctx, store.TVTitleInput{SeriesID: series.ID, SeriesType: choice})
		if err != nil {
			t.Fatal(err)
		}
		want := title.SeriesTypeStandard
		if choice != nil {
			want = *choice
		}
		if show.SeriesType == nil || *show.SeriesType != want {
			t.Errorf("choice %s: Title type %v", fmt.Sprint(choice), show.SeriesType)
		}
	}
}

// TestSetTVSeriesType checks that a choice creates or updates only the
// series' TV Title, reports whether it changed, and leaves the suggestion.
func TestSetTVSeriesType(t *testing.T) {
	ctx := t.Context()
	db := openTVTestStore(t)
	set := func(seriesID int64, choice title.SeriesType) bool {
		t.Helper()
		var changed bool
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			var err error
			changed, err = SetTVSeriesType(ctx, tx, seriesID, choice)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return changed
	}
	typeOf := func(seriesID int64) title.SeriesType {
		t.Helper()
		row := db.Catalog.Title.Query().Where(title.EntityIDEQ(seriesID)).OnlyX(ctx)
		return *row.SeriesType
	}

	// Without a Title, a daily choice creates one; standard is no change.
	daily, standard := createTVTestSeries(t, db, 801), createTVTestSeries(t, db, 802)
	if !set(daily.ID, title.SeriesTypeDaily) || typeOf(daily.ID) != title.SeriesTypeDaily {
		t.Fatalf("daily choice without a Title: %s", typeOf(daily.ID))
	}
	if set(standard.ID, title.SeriesTypeStandard) || typeOf(standard.ID) != title.SeriesTypeStandard {
		t.Fatalf("standard choice without a Title: %s", typeOf(standard.ID))
	}

	// An existing Title is updated in place, and repeating a choice is a no-op.
	show := db.Catalog.Title.Query().Where(title.EntityIDEQ(daily.ID)).OnlyX(ctx)
	if set(daily.ID, title.SeriesTypeDaily) {
		t.Fatal("repeating daily reported a change")
	}
	if !set(daily.ID, title.SeriesTypeStandard) || typeOf(daily.ID) != title.SeriesTypeStandard {
		t.Fatalf("standard choice kept %s", typeOf(daily.ID))
	}
	if titles := db.Catalog.Title.Query().CountX(ctx); titles != 2 || db.Catalog.Title.GetX(ctx, show.ID).EntityID == nil {
		t.Fatalf("choices created %d Titles", titles)
	}
	if typeOf(standard.ID) != title.SeriesTypeStandard {
		t.Fatal("a choice changed another series")
	}
	if info := db.Catalog.SeriesInfo.GetX(ctx, daily.ID); info.SuggestedSeriesType != seriesinfo.SuggestedSeriesTypeDaily {
		t.Fatalf("a choice changed the suggestion to %s", info.SuggestedSeriesType)
	}

	// A series that is not in the catalog is not found.
	err := db.Transact(ctx, func(tx *store.Tx) error {
		_, err := SetTVSeriesType(ctx, tx, 999_999, title.SeriesTypeDaily)
		return err
	})
	if !ent.IsNotFound(err) {
		t.Fatalf("unknown series: %v", err)
	}
}
