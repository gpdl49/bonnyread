package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"

	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
)

func openTVTestStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func createTVTestSeries(t *testing.T, db *store.Store, tvdbID int64) *ent.Entity {
	t.Helper()
	row, err := db.CreateTVSeries(t.Context(), store.TVSeriesInput{
		TVDBID: tvdbID, Title: "Signal Station", SuggestedSeriesType: seriesinfo.SuggestedSeriesTypeDaily,
		OriginalLanguage: "en", Status: entity.StatusContinuing,
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func createTVTestSeason(t *testing.T, db *store.Store, seriesID, tvdbID int64, number int) *ent.Entity {
	t.Helper()
	row, err := db.CreateTVSeason(t.Context(), store.TVSeasonInput{
		SeriesID: seriesID, TVDBID: tvdbID, Number: number, Title: "Station broadcasts",
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}
