package repo

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

// ingestFixture is an invented series. Every call returns separate memory.
func ingestFixture() store.TVCatalogSeries {
	return store.TVCatalogSeries{
		TVDBID: 900, Title: "The Paper Lighthouse", Year: new(2024), OriginalLanguage: "eng",
		Airing: TVDBAiring{OriginalCountry: "usa", AirsTime: "23:30"},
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

// catalogRows returns every row that ingestion can write, with its timestamps.
func catalogRows(t *testing.T, db *store.Store) []string {
	t.Helper()
	return catalogRowsIgnoringRefreshTime(t, db, 0)
}

func catalogRowsIgnoringRefreshTime(t *testing.T, db *store.Store, seriesID int64) []string {
	t.Helper()
	ctx := t.Context()
	var rows []string
	add := func(count int, row func(int) string, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for i := range count {
			rows = append(rows, row(i))
		}
	}
	entities, err := db.Catalog.Entity.Query().Order(ent.Asc(entity.FieldID)).All(ctx)
	add(len(entities), func(i int) string {
		row := entities[i]
		if row.ID == seriesID {
			row.RefreshedAt = nil
		}
		return row.String()
	}, err)
	infos, err := db.Catalog.SeriesInfo.Query().Order(ent.Asc("id")).All(ctx)
	add(len(infos), func(i int) string { return infos[i].String() }, err)
	items, err := db.Catalog.Item.Query().Order(ent.Asc(item.FieldID)).All(ctx)
	add(len(items), func(i int) string { return items[i].String() }, err)
	episodes, err := db.Catalog.EpisodeInfo.Query().Order(ent.Asc("id")).All(ctx)
	add(len(episodes), func(i int) string { return episodes[i].String() }, err)
	ids, err := db.Catalog.ExternalID.Query().Order(ent.Asc(externalid.FieldID)).All(ctx)
	add(len(ids), func(i int) string { return ids[i].String() }, err)
	return rows
}

func mustIngest(t *testing.T, db *store.Store, input store.TVCatalogSeries, wantCreated bool) *ent.Entity {
	t.Helper()
	series, created, err := db.IngestTVSeries(t.Context(), input)
	if err != nil || created != wantCreated {
		t.Fatalf("ingest: created %v (%v), want created %v", created, err, wantCreated)
	}
	return series
}

func mustEpisode(t *testing.T, db *store.Store, tvdbID int64) *ent.EpisodeInfo {
	t.Helper()
	episode, err := db.TVEpisodeByTVDBID(t.Context(), tvdbID)
	if err != nil {
		t.Fatal(err)
	}
	return episode
}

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
