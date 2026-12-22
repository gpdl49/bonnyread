package store

import (
	"fmt"
	"testing"

	"github.com/gpdl49/bonnyread/internal/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/store/ent/title"
)

// season returns an invented season with count episodes dated from firstAired.
func heuristicSeason(number, count int, firstAired string) TVCatalogSeason {
	season := TVCatalogSeason{TVDBID: int64(number) + 1, Number: number}
	for n := 1; n <= count; n++ {
		episode := TVCatalogEpisode{TVDBID: int64(number*1000 + n), Number: n}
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
		seasons []TVCatalogSeason
		daily   bool
	}{
		{"year seasons with a large one", []TVCatalogSeason{heuristicSeason(2025, 101, "2025-01-01"), heuristicSeason(2026, 3, "2026-01-01")}, true},
		{"undated large year season", []TVCatalogSeason{heuristicSeason(2025, 101, "")}, true},
		{"specials are ignored", []TVCatalogSeason{heuristicSeason(0, 2, "2025-03-01"), heuristicSeason(2025, 150, "2025-01-02")}, true},
		{"exactly 100 episodes", []TVCatalogSeason{heuristicSeason(2025, 100, "2025-01-01")}, false},
		{"numbered seasons", []TVCatalogSeason{heuristicSeason(1, 200, "2025-01-01")}, false},
		{"one numbered season among years", []TVCatalogSeason{heuristicSeason(1, 10, "2024-01-01"), heuristicSeason(2025, 150, "2025-01-01")}, false},
		{"number is not the air year", []TVCatalogSeason{heuristicSeason(2025, 150, "2019-05-01")}, false},
		{"implausible year", []TVCatalogSeason{heuristicSeason(1899, 150, "")}, false},
		{"only specials", []TVCatalogSeason{heuristicSeason(0, 150, "2025-01-01")}, false},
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
		show, err := db.CreateTVTitle(ctx, TVTitleInput{SeriesID: series.ID, SeriesType: choice})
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
