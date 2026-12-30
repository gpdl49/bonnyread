package repo

import (
	"testing"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func ingestFixture() store.TVCatalogSeries {
	return store.TVCatalogSeries{
		TVDBID: 900, Title: "The Paper Lighthouse", Year: new(2024), OriginalLanguage: "eng",
		Airing: metadatarepo.TVDBAiring{OriginalCountry: "usa", AirsTime: "23:30"},
		Seasons: []store.TVCatalogSeason{
			{TVDBID: 910, Number: 0, Episodes: []store.TVCatalogEpisode{
				{TVDBID: 920, Title: "Keeper's Log", Number: 1, AiredBeforeSeason: new(1), AiredBeforeEpisode: new(2)},
				{TVDBID: 921, Title: "Afterglow", Number: 2, AbsoluteNumber: new(3), AiredAfterSeason: new(1)},
			}},
			{TVDBID: 911, Number: 1, Title: "Fog", Episodes: []store.TVCatalogEpisode{
				{TVDBID: 930, Title: "First Lamp", Number: 1, AbsoluteNumber: new(1), AirDate: new("2024-07-15")},
				{TVDBID: 931, Number: 2, AbsoluteNumber: new(2), AirDate: new("2024-11-04")},
			}},
			{TVDBID: 912, Number: 2, Title: " ", Episodes: []store.TVCatalogEpisode{{TVDBID: 940, Title: "\t", Number: 1}}},
		},
	}
}

func mustIngest(t *testing.T, db *store.Store, input store.TVCatalogSeries, wantCreated bool) *ent.Entity {
	t.Helper()
	series, created, err := db.IngestTVSeries(t.Context(), input)
	if err != nil || created != wantCreated {
		t.Fatalf("ingest: created %v (%v), want created %v", created, err, wantCreated)
	}
	return series
}

func eachTVAcquisitionEngine(t *testing.T, test func(*testing.T, store.DatabaseConfig)) {
	t.Run("sqlite", func(t *testing.T) { test(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { test(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}
