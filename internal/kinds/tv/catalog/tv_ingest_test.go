package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// ingestFixture is an invented series. Every call returns separate memory.
func ingestFixture() model.TVCatalogSeries {
	return model.TVCatalogSeries{
		TVDBID: 900, Title: "The Paper Lighthouse", Year: new(2024), OriginalLanguage: "eng",
		Airing: &testEpisodeAiring{OriginalCountry: "usa", AirsTime: "23:30"},
		Seasons: []model.TVCatalogSeason{
			{TVDBID: 910, Number: 0, Episodes: []model.TVCatalogEpisode{
				{TVDBID: 920, Title: "Keeper's Log", Number: 1, AiredBeforeSeason: new(1), AiredBeforeEpisode: new(2)},
				{TVDBID: 921, Title: "Afterglow", Number: 2, AbsoluteNumber: new(3), AiredAfterSeason: new(1)},
			}},
			{TVDBID: 911, Number: 1, Title: "Fog", Episodes: []model.TVCatalogEpisode{
				{TVDBID: 930, Title: "First Lamp", Number: 1, AbsoluteNumber: new(1), AirDate: new("2024-07-15")},
				{TVDBID: 931, Number: 2, AbsoluteNumber: new(2), AirDate: new("2024-11-04")},
			}},
			{TVDBID: 912, Number: 2, Title: " ", Episodes: []model.TVCatalogEpisode{{TVDBID: 940, Title: "\t", Number: 1}}},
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

func mustIngest(t *testing.T, db *store.Store, input model.TVCatalogSeries, wantCreated bool) *ent.Entity {
	t.Helper()
	series, created, err := IngestTVSeries(t.Context(), db, input)
	if err != nil || created != wantCreated {
		t.Fatalf("ingest: created %v (%v), want created %v", created, err, wantCreated)
	}
	return series
}

func TestIngestTVSeries(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testIngestTVSeries(t, openTVTestStore(t)) })
	t.Run("postgres", func(t *testing.T) {
		db, err := store.OpenConfigured(t.Context(), t.TempDir(), store.PostgreSQL(storetest.PostgresDSN(t)), store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		testIngestTVSeries(t, db)
	})
}

func testIngestTVSeries(t *testing.T, db *store.Store) {
	ctx := t.Context()
	series := mustIngest(t, db, ingestFixture(), true)
	if got, err := db.TVSeriesByTVDBID(ctx, 900); err != nil || got.ID != series.ID || got.Title != "The Paper Lighthouse" ||
		got.Year == nil || *got.Year != 2024 || got.CatalogState != entity.CatalogStateComplete {
		t.Fatalf("series = %v (%v)", got, err)
	}
	for number, want := range map[int]struct{ id, title string }{0: {"910", "Specials"}, 1: {"911", "Fog"}, 2: {"912", "Season 2"}} {
		season, err := db.TVSeason(ctx, series.ID, number)
		if err != nil || season.Title != want.title {
			t.Fatalf("season %d = %v (%v), want title %q", number, season, err, want.title)
		}
		id, err := db.Catalog.ExternalID.Query().Where(externalid.EntityIDEQ(season.ID)).Only(ctx)
		if err != nil || id.Provider != "tvdb" || id.Namespace != "season" || id.Value != want.id {
			t.Fatalf("season %d identity = %v (%v)", number, id, err)
		}
	}
	for _, want := range []struct {
		id                        int64
		season, number            int
		title                     string
		absolute, before, episode *int
		after                     *int
		airDate                   *string
		release                   string
	}{
		{id: 920, season: 0, number: 1, title: "Keeper's Log", before: new(1), episode: new(2)},
		{id: 921, season: 0, number: 2, title: "Afterglow", absolute: new(3), after: new(1)},
		// The local dates stay put while the instants cross into the next UTC
		// day, one in daylight saving time and one in standard time.
		{id: 930, season: 1, number: 1, title: "First Lamp", absolute: new(1), airDate: new("2024-07-15"), release: "2024-07-16T03:30:00Z"},
		{id: 931, season: 1, number: 2, title: "TBA", absolute: new(2), airDate: new("2024-11-04"), release: "2024-11-05T04:30:00Z"},
		{id: 940, season: 2, number: 1, title: "TBA"},
	} {
		got, err := db.TVEpisodeByTVDBID(ctx, want.id)
		if err != nil {
			t.Fatal(err)
		}
		node := got.Edges.Item
		var release string
		if node.ReleaseAt != nil {
			release = node.ReleaseAt.UTC().Format(time.RFC3339)
		}
		if got.SeasonNumber != want.season || got.EpisodeNumber != want.number || node.Title != want.title || release != want.release ||
			!reflect.DeepEqual(got.AbsoluteNumber, want.absolute) || !reflect.DeepEqual(got.AirDate, want.airDate) ||
			!reflect.DeepEqual(got.AiredBeforeSeason, want.before) || !reflect.DeepEqual(got.AiredBeforeEpisode, want.episode) ||
			!reflect.DeepEqual(got.AiredAfterSeason, want.after) {
			t.Errorf("episode %d = %v, item %v", want.id, got, node)
		}
	}

	// A replay writes nothing, and ignores fields that ingestion does not supply.
	if err := db.Catalog.EpisodeInfo.UpdateOneID(mustEpisode(t, db, 930).ID).SetSceneSeason(4).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	before := catalogRows(t, db)
	if replayed := mustIngest(t, db, ingestFixture(), false); replayed.ID != series.ID {
		t.Fatalf("replay returned series %d, want %d", replayed.ID, series.ID)
	}
	if after := catalogRows(t, db); !reflect.DeepEqual(after, before) {
		t.Fatalf("replay changed the catalog:\n got %v\nwant %v", after, before)
	}
}

func mustEpisode(t *testing.T, db *store.Store, tvdbID int64) *ent.EpisodeInfo {
	t.Helper()
	episode, err := db.TVEpisodeByTVDBID(t.Context(), tvdbID)
	if err != nil {
		t.Fatal(err)
	}
	return episode
}

func TestIngestTVSeriesRefusesChanges(t *testing.T) {
	db := openTVTestStore(t)
	mustIngest(t, db, ingestFixture(), true)
	before := catalogRows(t, db)
	fog := func(s *model.TVCatalogSeries) *model.TVCatalogSeason { return &s.Seasons[1] }
	for _, test := range []struct {
		name   string
		change func(*model.TVCatalogSeries)
	}{
		{"series title", func(s *model.TVCatalogSeries) { s.Title = "Renamed" }},
		{"year", func(s *model.TVCatalogSeries) { s.Year = nil }},
		{"language", func(s *model.TVCatalogSeries) { s.OriginalLanguage = "fra" }},
		{"schedule", func(s *model.TVCatalogSeries) { s.Airing.(*testEpisodeAiring).AirsTime = "22:00" }},
		{"season title", func(s *model.TVCatalogSeries) { fog(s).Title = "Mist" }},
		{"season number", func(s *model.TVCatalogSeries) { s.Seasons[2].Number = 3 }},
		{"season identity", func(s *model.TVCatalogSeries) { fog(s).TVDBID = 999 }},
		{"added season", func(s *model.TVCatalogSeries) {
			s.Seasons = append(s.Seasons, model.TVCatalogSeason{TVDBID: 913, Number: 3})
		}},
		{"removed season", func(s *model.TVCatalogSeries) { s.Seasons = s.Seasons[:2] }},
		{"episode title", func(s *model.TVCatalogSeries) { fog(s).Episodes[1].Title = "Named at last" }},
		{"episode number", func(s *model.TVCatalogSeries) { fog(s).Episodes[1].Number = 3 }},
		{"absolute number", func(s *model.TVCatalogSeries) { fog(s).Episodes[0].AbsoluteNumber = nil }},
		{"air date", func(s *model.TVCatalogSeries) { fog(s).Episodes[0].AirDate = new("2024-07-16") }},
		{"placement", func(s *model.TVCatalogSeries) { s.Seasons[0].Episodes[0].AiredBeforeEpisode = new(1) }},
		{"added episode", func(s *model.TVCatalogSeries) {
			fog(s).Episodes = append(fog(s).Episodes, model.TVCatalogEpisode{TVDBID: 932, Number: 3})
		}},
		{"removed episode", func(s *model.TVCatalogSeries) { fog(s).Episodes = fog(s).Episodes[:1] }},
		{"repeated episode", func(s *model.TVCatalogSeries) { fog(s).Episodes[1] = fog(s).Episodes[0] }},
		{"moved episode", func(s *model.TVCatalogSeries) {
			s.Seasons[2].Episodes = append(s.Seasons[2].Episodes, fog(s).Episodes[1])
			fog(s).Episodes = fog(s).Episodes[:1]
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := ingestFixture()
			test.change(&input)
			series, created, err := IngestTVSeries(t.Context(), db, input)
			if !errors.Is(err, ErrTVCatalogDiffers) || series != nil || created {
				t.Fatalf("got %v, %v, %v, want ErrTVCatalogDiffers", series, created, err)
			}
			if after := catalogRows(t, db); !reflect.DeepEqual(after, before) {
				t.Fatal("a refused ingestion changed the catalog")
			}
		})
	}
}

// A superseded TVDB ID must not be reported as an unchanged replay.
func TestIngestTVSeriesRefusesMergedID(t *testing.T) {
	db := openTVTestStore(t)
	series := mustIngest(t, db, ingestFixture(), true)
	if err := db.Catalog.ExternalID.Create().SetProvider("tvdb").SetNamespace("series").SetValue("899").SetEntityID(series.ID).
		SetState(externalid.StateMerged).SetMergedIntoValue("900").Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	input := ingestFixture()
	input.TVDBID = 899
	if _, _, err := IngestTVSeries(t.Context(), db, input); !errors.Is(err, ErrTVCatalogDiffers) {
		t.Fatalf("merged series ID: %v", err)
	}
}

func TestIngestTVSeriesIsAtomic(t *testing.T) {
	last := func(s *model.TVCatalogSeries) *model.TVCatalogEpisode { return &s.Seasons[2].Episodes[0] }
	for _, test := range []struct {
		name, mention string
		change        func(*model.TVCatalogSeries)
	}{
		{"invalid date", "episode 940", func(s *model.TVCatalogSeries) { last(s).AirDate = new("2024-02-30") }},
		{"nonexistent local time", "episode 940", func(s *model.TVCatalogSeries) {
			s.Airing.(*testEpisodeAiring).AirsTime = "02:30"
			last(s).AirDate = new("2024-03-10")
		}},
		{"unknown country", "episode 930", func(s *model.TVCatalogSeries) { s.Airing.(*testEpisodeAiring).OriginalCountry = "zzz" }},
		{"negative number", "episode 940", func(s *model.TVCatalogSeries) { last(s).Number = -1 }},
		{"placement outside specials", "episode 940", func(s *model.TVCatalogSeries) { last(s).AiredAfterSeason = new(1) }},
		{"missing episode ID", "episode 0", func(s *model.TVCatalogSeries) { last(s).TVDBID = 0 }},
		{"repeated episode ID", "episode 930", func(s *model.TVCatalogSeries) { last(s).TVDBID = 930 }},
		{"repeated season number", "season 912", func(s *model.TVCatalogSeries) { s.Seasons[2].Number = 1 }},
		{"episode of another series", "episode 700", func(s *model.TVCatalogSeries) { last(s).TVDBID = 700 }},
		{"nameless series", "series 900", func(s *model.TVCatalogSeries) { s.Title = "" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			db := openTVTestStore(t)
			mustIngest(t, db, model.TVCatalogSeries{TVDBID: 500, Title: "Neighbour", Seasons: []model.TVCatalogSeason{
				{TVDBID: 600, Number: 1, Episodes: []model.TVCatalogEpisode{{TVDBID: 700, Number: 1}}},
			}}, true)
			before := catalogRows(t, db)
			input := ingestFixture()
			test.change(&input)
			series, created, err := IngestTVSeries(t.Context(), db, input)
			if err == nil || !strings.Contains(err.Error(), test.mention) || series != nil || created {
				t.Fatalf("got %v, %v, %v, want an error about %s", series, created, err, test.mention)
			}
			if after := catalogRows(t, db); !reflect.DeepEqual(after, before) {
				t.Fatalf("a failed ingestion left rows:\n got %v\nwant %v", after, before)
			}
			// The failure leaves nothing that blocks a corrected snapshot.
			mustIngest(t, db, ingestFixture(), true)
		})
	}
}

func TestIngestTVSeriesConcurrently(t *testing.T) {
	db := openTVTestStore(t)
	type result struct {
		id      int64
		created bool
		err     error
	}
	results := make(chan result)
	const callers = 4
	for range callers {
		go func() {
			series, created, err := IngestTVSeries(context.WithoutCancel(t.Context()), db, ingestFixture())
			if err != nil {
				results <- result{err: err}
				return
			}
			results <- result{id: series.ID, created: created}
		}()
	}
	created, ids := 0, map[int64]bool{}
	for range callers {
		got := <-results
		if got.err != nil {
			t.Error(got.err)
			continue
		}
		ids[got.id] = true
		if got.created {
			created++
		}
	}
	if created != 1 || len(ids) != 1 {
		t.Fatalf("%d calls created %d series with IDs %v", callers, created, ids)
	}
}

type testEpisodeAiring struct {
	OriginalCountry, AirsTime string
}

func (airing *testEpisodeAiring) ReleaseAt(date *string) (*time.Time, error) {
	if date == nil {
		return nil, nil
	}
	if airing.OriginalCountry != "usa" {
		return nil, errors.New("unknown fixture country")
	}
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		return nil, err
	}
	stamp := *date + " " + airing.AirsTime
	at, err := time.ParseInLocation("2006-01-02 15:04", stamp, zone)
	if err != nil || at.Format("2006-01-02 15:04") != stamp {
		return nil, errors.New("invalid fixture air time")
	}
	return new(at.UTC()), nil
}
