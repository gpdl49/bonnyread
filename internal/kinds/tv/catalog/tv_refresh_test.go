package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// eachTVEngine runs a test on SQLite, and on store.PostgreSQL when it is configured.
func eachTVEngine(t *testing.T, test func(*testing.T, *store.Store)) {
	t.Run("sqlite", func(t *testing.T) { test(t, openTVTestStore(t)) })
	t.Run("postgres", func(t *testing.T) {
		db, err := store.OpenConfigured(t.Context(), t.TempDir(), store.PostgreSQL(storetest.PostgresDSN(t)), store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		test(t, db)
	})
}

func mustRefresh(t *testing.T, db *store.Store, input model.TVCatalogSeries) *ent.Entity {
	t.Helper()
	if input.FetchStartedAt.IsZero() {
		input.FetchStartedAt = time.Now()
	}
	series, err := RefreshTVSeries(t.Context(), db, input)
	if err != nil {
		t.Fatal(err)
	}
	if series.RefreshedAt == nil || !series.RefreshedAt.Equal(input.FetchStartedAt.Truncate(time.Microsecond)) {
		t.Fatalf("refreshed at %v, want the fetch time %v", series.RefreshedAt, input.FetchStartedAt)
	}
	return series
}

func tvEpisode(t *testing.T, db *store.Store, id int64) *ent.EpisodeInfo {
	t.Helper()
	episode, err := db.TVEpisodeByTVDBID(t.Context(), id)
	if err != nil {
		t.Fatalf("episode %d: %v", id, err)
	}
	return episode
}

func tvSeasonRow(t *testing.T, db *store.Store, id string) *ent.Entity {
	t.Helper()
	row, err := db.Catalog.ExternalID.Query().Where(externalid.NamespaceEQ("season"), externalid.ValueEQ(id)).QueryEntity().Only(t.Context())
	if err != nil {
		t.Fatalf("season %s: %v", id, err)
	}
	return row
}

// checkTVPlace checks an episode's number and every mirror of its season.
func checkTVPlace(t *testing.T, db *store.Store, id int64, season *ent.Entity, number int) {
	t.Helper()
	got := tvEpisode(t, db, id)
	node := got.Edges.Item
	if got.SeasonID != season.ID || got.SeasonNumber != *season.Number || got.EpisodeNumber != number ||
		node.ContainerID == nil || *node.ContainerID != season.ID || node.SortKey != float64(number) {
		t.Errorf("episode %d is at %v, item %v; want season row %d number %d, episode %d", id, got, node, season.ID, *season.Number, number)
	}
}

func TestRefreshTVSeriesUpdatesAndAdds(t *testing.T) {
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		created := mustIngest(t, db, ingestFixture(), true)
		first := tvEpisode(t, db, 930)
		fog := tvSeasonRow(t, db, "911")
		input := ingestFixture()
		input.Title, input.Year, input.OriginalLanguage, input.Airing.(*testEpisodeAiring).AirsTime = "Paper Lighthouse", nil, "fra", "20:00"
		input.Seasons[0].Episodes[0].AiredBeforeSeason, input.Seasons[0].Episodes[0].AiredBeforeEpisode = nil, nil
		input.Seasons[1].Title = "Mist"
		input.Seasons[1].Episodes[0].Title = "Lamp One"
		input.Seasons[1].Episodes[0].AbsoluteNumber = nil
		input.Seasons[1].Episodes[1].AirDate = nil
		runtimeMin := 39
		input.Seasons[1].Episodes = append(input.Seasons[1].Episodes, model.TVCatalogEpisode{TVDBID: 932, Title: "Third Lamp", Number: 3, RuntimeMin: &runtimeMin})
		input.Seasons = append(input.Seasons, model.TVCatalogSeason{TVDBID: 913, Number: 3, Episodes: []model.TVCatalogEpisode{{TVDBID: 950, Number: 1}}})

		series := mustRefresh(t, db, input)
		info, err := db.Catalog.SeriesInfo.Get(ctx, series.ID)
		if err != nil || series.ID != created.ID || series.Title != "Paper Lighthouse" || series.SortTitle != "Paper Lighthouse" ||
			series.CleanTitle != "paper lighthouse" || series.Year != nil || info.OriginalLanguage != "fra" {
			t.Fatalf("series = %v, info %v (%v)", series, info, err)
		}
		if got := tvSeasonRow(t, db, "911"); got.ID != fog.ID || got.Title != "Mist" || got.SortTitle != "Mist" || got.CleanTitle != "mist" {
			t.Errorf("season = %v", got)
		}
		got := tvEpisode(t, db, 930)
		if got.ID != first.ID || got.Edges.Item.Title != "Lamp One" || got.Edges.Item.CleanTitle != "lamp one" || got.AbsoluteNumber != nil ||
			got.Edges.Item.ReleaseAt == nil || got.Edges.Item.ReleaseAt.UTC().Format("2006-01-02T15:04") != "2024-07-16T00:00" {
			t.Errorf("updated episode = %v, item %v", got, got.Edges.Item)
		}
		if got := tvEpisode(t, db, 931); got.AirDate != nil || got.Edges.Item.ReleaseAt != nil || got.Edges.Item.ReleasePrecision != item.ReleasePrecisionUnknown {
			t.Errorf("undated episode = %v, item %v", got, got.Edges.Item)
		}
		if got := tvEpisode(t, db, 920); got.AiredBeforeSeason != nil || got.AiredBeforeEpisode != nil {
			t.Errorf("unplaced special = %v", got)
		}
		checkTVPlace(t, db, 932, fog, 3)
		if runtime := tvEpisode(t, db, 932).Edges.Item.RuntimeMin; !equalPtr(runtime, &runtimeMin) {
			t.Error("episode added during refresh is missing its 39-minute runtime")
		}
		checkTVPlace(t, db, 950, tvSeasonRow(t, db, "913"), 1)
		// Ingestion compares every field, so it confirms the whole result.
		mustIngest(t, db, input, false)
	})
}

func TestRefreshTVSeriesUnchanged(t *testing.T) {
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		mustIngest(t, db, ingestFixture(), true)
		// Compare persisted timestamps, which have microsecond precision in store.PostgreSQL.
		created := tvSeriesRow(t, db)
		before := catalogRowsIgnoringRefreshTime(t, db, created.ID)
		refreshed := mustRefresh(t, db, ingestFixture())
		if !refreshed.UpdatedAt.Equal(created.UpdatedAt) || !tvSeriesRow(t, db).UpdatedAt.Equal(created.UpdatedAt) {
			t.Error("an unchanged series got a new updated_at")
		}
		if deltas := tvDeltas(t, db); len(deltas) != 0 {
			t.Errorf("unchanged refresh published %v", deltas)
		}
		if after := catalogRowsIgnoringRefreshTime(t, db, created.ID); !slices.Equal(after, before) {
			t.Fatalf("unchanged refresh wrote rows:\n got %v\nwant %v", after, before)
		}
	})
}

func TestRefreshTVSeriesRenumbers(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*model.TVCatalogSeries)
	}{
		{"episode swap", func(s *model.TVCatalogSeries) {
			s.Seasons[1].Episodes[0].Number, s.Seasons[1].Episodes[1].Number = 2, 1
		}},
		{"insertion shifts later episodes", func(s *model.TVCatalogSeries) {
			s.Seasons[1].Episodes[0].Number, s.Seasons[1].Episodes[1].Number = 2, 3
			s.Seasons[1].Episodes = append(s.Seasons[1].Episodes, model.TVCatalogEpisode{TVDBID: 929, Number: 1})
		}},
		{"season swap", func(s *model.TVCatalogSeries) { s.Seasons[1].Number, s.Seasons[2].Number = 2, 1 }},
		{"specials become a regular season", func(s *model.TVCatalogSeries) {
			s.Seasons[0].Number, s.Seasons[1].Number = 1, 0
			for i := range s.Seasons[0].Episodes {
				episode := &s.Seasons[0].Episodes[i]
				episode.AiredBeforeSeason, episode.AiredBeforeEpisode, episode.AiredAfterSeason = nil, nil, nil
			}
			s.Seasons[1].Episodes[0].AiredAfterSeason = new(1)
		}},
		{"episodes trade seasons at one number", func(s *model.TVCatalogSeries) {
			a, b := &s.Seasons[1].Episodes[0], &s.Seasons[2].Episodes[0]
			*a, *b = *b, *a
		}},
		{"placed special trades with an episode", func(s *model.TVCatalogSeries) {
			a, b := &s.Seasons[0].Episodes[0], &s.Seasons[1].Episodes[0]
			*a, *b = *b, *a
			a.AiredAfterSeason, b.AiredBeforeSeason, b.AiredBeforeEpisode = new(1), nil, nil
		}},
		{"split into a new season", func(s *model.TVCatalogSeries) {
			moved := s.Seasons[1].Episodes[1]
			moved.Number = 1
			s.Seasons[1].Episodes = s.Seasons[1].Episodes[:1]
			s.Seasons[2].Number = 3
			s.Seasons = append(s.Seasons, model.TVCatalogSeason{TVDBID: 913, Number: 2, Episodes: []model.TVCatalogEpisode{moved}})
		}},
		{"season swap with episodes trading rows", func(s *model.TVCatalogSeries) {
			s.Seasons[1].Number, s.Seasons[2].Number = 2, 1
			s.Seasons[1].Episodes, s.Seasons[2].Episodes = s.Seasons[2].Episodes, s.Seasons[1].Episodes
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			eachTVEngine(t, func(t *testing.T, db *store.Store) {
				mustIngest(t, db, ingestFixture(), true)
				seasonIDs, episodeIDs := map[string]int64{}, map[int64]int64{}
				for _, id := range []string{"910", "911", "912"} {
					seasonIDs[id] = tvSeasonRow(t, db, id).ID
				}
				for _, id := range []int64{920, 921, 930, 931, 940} {
					episodeIDs[id] = tvEpisode(t, db, id).ID
				}
				input := ingestFixture()
				test.change(&input)
				mustRefresh(t, db, input)
				for id, row := range seasonIDs {
					if got := tvSeasonRow(t, db, id).ID; got != row {
						t.Errorf("season %s moved from row %d to %d", id, row, got)
					}
				}
				for id, row := range episodeIDs {
					if got := tvEpisode(t, db, id).ID; got != row {
						t.Errorf("episode %d moved from row %d to %d", id, row, got)
					}
				}
				seasons, err := resolveSeries(input)
				if err != nil {
					t.Fatal(err)
				}
				for _, season := range seasons {
					row, err := db.TVSeason(t.Context(), tvSeriesRow(t, db).ID, season.Number)
					if err != nil {
						t.Fatal(err)
					}
					for _, episode := range season.episodes {
						checkTVPlace(t, db, episode.TVDBID, row, episode.EpisodeNumber)
					}
				}
				mustIngest(t, db, input, false)
				// The original order comes back too.
				if len(input.Seasons) == 3 && !strings.HasPrefix(test.name, "insertion") {
					mustRefresh(t, db, ingestFixture())
					mustIngest(t, db, ingestFixture(), false)
				}
			})
		})
	}
}

func tvSeriesRow(t *testing.T, db *store.Store) *ent.Entity {
	t.Helper()
	series, err := db.TVSeriesByTVDBID(t.Context(), 900)
	if err != nil {
		t.Fatal(err)
	}
	return series
}

func TestRefreshTVSeriesPreservesOtherData(t *testing.T) {
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		series := mustIngest(t, db, ingestFixture(), true)
		show, err := db.CreateTVTitle(ctx, store.TVTitleInput{SeriesID: series.ID, UseSceneNumbering: new(true), IncludeSpecials: true})
		must(err)
		must(db.Catalog.RootFolder.Create().SetID("tv").SetPath("/fixtures/tv").SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).Exec(ctx))
		must(db.Catalog.SlotDefinition.Create().SetID("tv-hd").SetName("HD").SetMediaKind(slotdefinition.MediaKindTv).
			SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("HD").Exec(ctx))
		slot, err := db.CreateTVTitleSlot(ctx, store.TVTitleSlotInput{TitleID: show.ID, SlotDefinitionID: "tv-hd", RootFolderID: "tv",
			Path: "Paper Lighthouse", QualityProfileID: 1, Monitored: new(false), SeasonFolder: new(false)})
		must(err)
		alias, err := db.CreateTVSceneTitle(ctx, store.TVSceneTitleInput{SeriesID: series.ID, Title: "Lighthouse S2",
			Source: alttitle.SourceXem, Usage: alttitle.UsageParse, SeasonScope: 2})
		must(err)
		userAlias, err := db.Catalog.AltTitle.Create().SetEntityID(series.ID).SetTitle("Lamp Show").SetCleanTitle("lamp show").
			SetSource(alttitle.SourceUser).SetUsage(alttitle.UsageSearch).Save(ctx)
		must(err)
		must(db.Catalog.Entity.UpdateOneID(series.ID).SetSortTitle("lighthouse, paper").SetStatus(entity.StatusEnded).
			SetAttrs(map[string]any{"note": "kept"}).Exec(ctx))
		episode := tvEpisode(t, db, 930)
		must(db.Catalog.EpisodeInfo.UpdateOneID(episode.ID).SetSceneSeason(4).SetSceneEpisode(5).SetSceneAbsolute(6).
			SetUnverifiedScene(true).SetFinale("season").Exec(ctx))
		must(db.Catalog.Item.UpdateOneID(episode.ID).SetRuntimeMin(42).Exec(ctx))
		must(db.Catalog.ExternalID.Create().SetProvider("imdb").SetNamespace("episode").SetValue("tt930").SetItemID(episode.ID).Exec(ctx))

		show, err = db.Catalog.Title.Get(ctx, show.ID)
		must(err)
		slot, err = db.Catalog.TitleSlot.Get(ctx, slot.ID)
		must(err)
		alias, err = db.Catalog.AltTitle.Get(ctx, alias.ID)
		must(err)
		userAlias, err = db.Catalog.AltTitle.Get(ctx, userAlias.ID)
		must(err)

		input := ingestFixture()
		input.Title = "Renamed Lighthouse"
		input.Seasons[1].Number, input.Seasons[2].Number = 2, 1
		input.Seasons[1].Episodes[0].Number, input.Seasons[1].Episodes[1].Number = 2, 1
		got := mustRefresh(t, db, input)
		if got.Title != "Renamed Lighthouse" || got.SortTitle != "lighthouse, paper" || got.Status != entity.StatusEnded || got.Attrs["note"] != "kept" {
			t.Errorf("series = %v", got)
		}
		after := tvEpisode(t, db, 930)
		if after.SeasonNumber != 2 || after.EpisodeNumber != 2 || *after.SceneSeason != 4 || *after.SceneEpisode != 5 ||
			*after.SceneAbsolute != 6 || !after.UnverifiedScene || after.Finale == nil || *after.Finale != "season" ||
			after.Edges.Item.RuntimeMin == nil || *after.Edges.Item.RuntimeMin != 42 {
			t.Errorf("episode = %v, item %v", after, after.Edges.Item)
		}
		if ok, err := db.Catalog.ExternalID.Query().Where(externalid.ValueEQ("tt930"), externalid.ItemIDEQ(episode.ID)).Exist(ctx); err != nil || !ok {
			t.Errorf("other provider ID was lost (%v)", err)
		}
		keptShow, err := db.Catalog.Title.Get(ctx, show.ID)
		must(err)
		keptSlot, err := db.Catalog.TitleSlot.Get(ctx, slot.ID)
		must(err)
		keptAlias, err := db.Catalog.AltTitle.Get(ctx, alias.ID)
		must(err)
		keptUserAlias, err := db.Catalog.AltTitle.Get(ctx, userAlias.ID)
		must(err)
		for _, pair := range [][2]bool{
			{keptShow.UseSceneNumbering != nil && *keptShow.UseSceneNumbering && keptShow.IncludeSpecials, keptShow.UpdatedAt.Equal(show.UpdatedAt)},
			{!keptSlot.Monitored && keptSlot.Path == slot.Path && keptSlot.SeasonFolder != nil && !*keptSlot.SeasonFolder, keptSlot.UpdatedAt.Equal(slot.UpdatedAt)},
			{keptAlias.SeasonScope != nil && *keptAlias.SeasonScope == 2, keptAlias.UpdatedAt.Equal(alias.UpdatedAt)},
			{keptUserAlias.Title == "Lamp Show", keptUserAlias.UpdatedAt.Equal(userAlias.UpdatedAt)},
		} {
			if !pair[0] || !pair[1] {
				t.Errorf("library rows changed: %v, %v, %v, %v", keptShow, keptSlot, keptAlias, keptUserAlias)
			}
		}
	})
}

func TestRefreshTVSeriesKeepsOmittedRows(t *testing.T) {
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		mustIngest(t, db, ingestFixture(), true)
		fog, omitted, last := tvSeasonRow(t, db, "911"), tvEpisode(t, db, 931), tvEpisode(t, db, 940)
		input := ingestFixture()
		input.Seasons = input.Seasons[:2] // Omits season 912 and its episode.
		input.Seasons[1].Number = 5
		input.Seasons[1].Episodes = input.Seasons[1].Episodes[:1] // Omits 931.
		mustRefresh(t, db, input)

		season := tvSeasonRow(t, db, "911")
		if season.ID != fog.ID || *season.Number != 5 {
			t.Fatalf("season = %v", season)
		}
		// The omitted episode follows its season and changes in no other way.
		checkTVPlace(t, db, 931, season, 2)
		if got := tvEpisode(t, db, 931); got.ID != omitted.ID || got.Edges.Item.String() != omitted.Edges.Item.String() {
			t.Errorf("omitted episode = %v, was %v", got.Edges.Item, omitted.Edges.Item)
		}
		if got := tvEpisode(t, db, 940); got.String() != last.String() || got.Edges.Item.String() != last.Edges.Item.String() {
			t.Errorf("episode of an omitted season = %v, was %v", got, last)
		}
		if got := tvSeasonRow(t, db, "912"); *got.Number != 2 || got.CatalogState != entity.CatalogStateComplete {
			t.Errorf("omitted season = %v", got)
		}
		mustRefresh(t, db, ingestFixture())
		mustIngest(t, db, ingestFixture(), false)
	})
}

func TestRefreshTVSeriesRestoresListedStates(t *testing.T) {
	db := openTVTestStore(t)
	mustIngest(t, db, ingestFixture(), true)
	season, episode := tvSeasonRow(t, db, "911"), tvEpisode(t, db, 930)
	if err := db.Catalog.Entity.UpdateOneID(season.ID).SetCatalogState(entity.CatalogStateTombstoned).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.Item.UpdateOneID(episode.ID).SetCatalogState(item.CatalogStateStub).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	mustRefresh(t, db, ingestFixture())
	mustIngest(t, db, ingestFixture(), false)
}

func TestRefreshTVSeriesRejects(t *testing.T) {
	conflict := func(err error) bool { return errors.Is(err, model.ErrTVRefreshConflict) }
	invalid := func(err error) bool { return !conflict(err) && !ent.IsConstraintError(err) }
	last := func(s *model.TVCatalogSeries) *model.TVCatalogEpisode { return &s.Seasons[2].Episodes[0] }
	tests := []struct {
		name, mention string
		check         func(error) bool
		change        func(*model.TVCatalogSeries)
	}{
		{"unknown series", "series 901", ent.IsNotFound, func(s *model.TVCatalogSeries) { s.TVDBID = 901 }},
		{"merged series ID", "series 899", conflict, func(s *model.TVCatalogSeries) { s.TVDBID = 899 }},
		{"omitted episode holds the number", "episode 939", conflict, func(s *model.TVCatalogSeries) { last(s).TVDBID = 939 }},
		{"omitted season holds the number", "season 919", conflict, func(s *model.TVCatalogSeries) { s.Seasons[2].TVDBID = 919 }},
		{"omitted placed special in a regular season", "season 910", conflict, func(s *model.TVCatalogSeries) {
			s.Seasons[0].Number, s.Seasons[0].Episodes = 4, nil
		}},
		{"episode of another series", "episode 700", conflict, func(s *model.TVCatalogSeries) { last(s).TVDBID, last(s).Number = 700, 9 }},
		{"season of another series", "season 600", conflict, func(s *model.TVCatalogSeries) { s.Seasons[2].TVDBID, s.Seasons[2].Number = 600, 9 }},
		{"retired episode ID", "episode 941", conflict, func(s *model.TVCatalogSeries) { last(s).TVDBID, last(s).Number = 941, 9 }},
		{"no fetch time", "fetch time", invalid, func(s *model.TVCatalogSeries) { s.FetchStartedAt = time.Time{} }},
		{"future fetch time", "fetch time", invalid, func(s *model.TVCatalogSeries) { s.FetchStartedAt = time.Now().Add(time.Hour) }},
		{"no series ID", "series ID", invalid, func(s *model.TVCatalogSeries) { s.TVDBID = 0 }},
		{"nameless series", "series 900", invalid, func(s *model.TVCatalogSeries) { s.Title = " " }},
		{"invalid year", "series 900", invalid, func(s *model.TVCatalogSeries) { s.Year = new(0) }},
		{"missing season ID", "season 0", invalid, func(s *model.TVCatalogSeries) { s.Seasons[2].TVDBID = 0 }},
		{"negative season number", "season 912", invalid, func(s *model.TVCatalogSeries) { s.Seasons[2].Number = -1 }},
		{"repeated season ID", "season 911", invalid, func(s *model.TVCatalogSeries) { s.Seasons[2].TVDBID = 911 }},
		{"repeated season number", "season 912", invalid, func(s *model.TVCatalogSeries) { s.Seasons[2].Number = 1 }},
		{"negative episode number", "episode 940", invalid, func(s *model.TVCatalogSeries) { last(s).Number = -1 }},
		{"negative absolute number", "episode 940", invalid, func(s *model.TVCatalogSeries) { last(s).AbsoluteNumber = new(-1) }},
		{"repeated episode ID", "episode 930", invalid, func(s *model.TVCatalogSeries) { last(s).TVDBID = 930 }},
		{"repeated episode number", "episode 931", invalid, func(s *model.TVCatalogSeries) { s.Seasons[1].Episodes[1].Number = 1 }},
		{"placement outside specials", "episode 940", invalid, func(s *model.TVCatalogSeries) { last(s).AiredAfterSeason = new(1) }},
		{"negative placement", "episode 920", invalid, func(s *model.TVCatalogSeries) { s.Seasons[0].Episodes[0].AiredBeforeSeason = new(-1) }},
		{"invalid date", "episode 940", invalid, func(s *model.TVCatalogSeries) { last(s).AirDate = new("2024-02-30") }},
		{"unknown country", "episode 930", invalid, func(s *model.TVCatalogSeries) { s.Airing.(*testEpisodeAiring).OriginalCountry = "zzz" }},
	}
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		series := mustIngest(t, db, ingestFixture(), true)
		mustIngest(t, db, model.TVCatalogSeries{TVDBID: 500, Title: "Neighbour", Seasons: []model.TVCatalogSeason{
			{TVDBID: 600, Number: 1, Episodes: []model.TVCatalogEpisode{{TVDBID: 700, Number: 1}}},
		}}, true)
		for _, retired := range []*ent.ExternalIDCreate{
			db.Catalog.ExternalID.Create().SetNamespace("series").SetValue("899").SetEntityID(series.ID).SetMergedIntoValue("900"),
			db.Catalog.ExternalID.Create().SetNamespace("episode").SetValue("941").SetItemID(tvEpisode(t, db, 940).ID).SetMergedIntoValue("940"),
		} {
			if err := retired.SetProvider("tvdb").SetState(externalid.StateMerged).Exec(ctx); err != nil {
				t.Fatal(err)
			}
		}
		before := catalogRows(t, db)
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				input := ingestFixture()
				input.Seasons[1].Title, input.FetchStartedAt = "Must not be stored", time.Now()
				test.change(&input)
				got, err := RefreshTVSeries(ctx, db, input)
				if err == nil || got != nil || !test.check(err) || !strings.Contains(err.Error(), test.mention) {
					t.Fatalf("got %v, %v, want an error about %s", got, err, test.mention)
				}
				if deltas := tvDeltas(t, db); len(deltas) != 0 {
					t.Fatalf("a refused refresh published %v", deltas)
				}
				if after := catalogRows(t, db); !slices.Equal(after, before) {
					t.Fatalf("a refused refresh changed rows:\n got %v\nwant %v", after, before)
				}
			})
		}
	})
}

// A write that fails late must undo the renumbering that came before it.
func TestRefreshTVSeriesRollsBack(t *testing.T) {
	db := openTVTestStore(t)
	mustIngest(t, db, ingestFixture(), true)
	if _, err := db.State.DB.ExecContext(t.Context(), `CREATE TRIGGER fail_refresh BEFORE UPDATE OF title ON entities
		WHEN NEW.kind = 'series' AND NEW.title = 'Doomed' BEGIN SELECT RAISE(ABORT, 'forced failure'); END`); err != nil {
		t.Fatal(err)
	}
	before := catalogRows(t, db)
	input := ingestFixture()
	input.Title, input.FetchStartedAt = "Doomed", time.Now()
	input.Seasons[1].Number, input.Seasons[2].Number = 2, 1
	input.Seasons[2].Episodes = append(input.Seasons[2].Episodes, model.TVCatalogEpisode{TVDBID: 941, Number: 2})
	if series, err := RefreshTVSeries(t.Context(), db, input); err == nil || series != nil || !strings.Contains(err.Error(), "forced failure") {
		t.Fatalf("got %v, %v, want the forced failure", series, err)
	}
	if after := catalogRows(t, db); !slices.Equal(after, before) {
		t.Fatalf("a failed refresh changed rows:\n got %v\nwant %v", after, before)
	}
}

func tvDeltas(t *testing.T, db *store.Store) []TVRefreshDelta {
	t.Helper()
	rows, err := db.Catalog.Event.Query().Where(event.TypeEQ(TVRefreshedEvent), event.TopicEQ("tv")).Order(ent.Asc(event.FieldID)).All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	deltas := make([]TVRefreshDelta, len(rows))
	for i, row := range rows {
		if err := json.Unmarshal(row.Data, &deltas[i]); err != nil {
			t.Fatal(err)
		}
	}
	return deltas
}

func TestRefreshTVSeriesRefusesStaleSnapshots(t *testing.T) {
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		created := mustIngest(t, db, ingestFixture(), true)
		refuse := func(at time.Time) {
			t.Helper()
			before, deltas := catalogRows(t, db), len(tvDeltas(t, db))
			input := ingestFixture()
			input.Title, input.FetchStartedAt = "Stale", at
			input.Seasons[1].Number, input.Seasons[2].Number = 2, 1
			if series, err := RefreshTVSeries(t.Context(), db, input); !errors.Is(err, model.ErrTVRefreshStale) || series != nil {
				t.Fatalf("snapshot from %v: got %v, %v", at, series, err)
			}
			if after := catalogRows(t, db); !slices.Equal(after, before) || len(tvDeltas(t, db)) != deltas {
				t.Fatalf("a stale refresh wrote rows:\n got %v\nwant %v", after, before)
			}
		}
		// Before the first refresh, the time that the series was added is the fence.
		refuse(created.CreatedAt.Add(-time.Microsecond))

		// The nanoseconds would round up to the next microsecond. A replay must
		// still match after the database has stored the time.
		time.Sleep(time.Millisecond)
		input := ingestFixture()
		input.Title = "Newer"
		input.FetchStartedAt = time.Now().Truncate(time.Microsecond).Add(-time.Microsecond + 999*time.Nanosecond).In(time.FixedZone("fixture", 5*3600))
		first := mustRefresh(t, db, input)
		before := catalogRows(t, db)
		// Another node's snapshot can have the same time. It must not win.
		other := ingestFixture()
		other.Title, other.FetchStartedAt = "Same time", input.FetchStartedAt
		other.Seasons[1].Number, other.Seasons[2].Number = 2, 1
		other.Seasons[2].Episodes = append(other.Seasons[2].Episodes, model.TVCatalogEpisode{TVDBID: 941, Number: 2})
		for _, same := range []model.TVCatalogSeries{input, other} {
			if got := mustRefresh(t, db, same); got.ID != first.ID || got.Title != "Newer" || !got.UpdatedAt.Equal(first.UpdatedAt) {
				t.Fatalf("refresh at the stored time returned %v, want %v", got, first)
			}
		}
		if after := catalogRows(t, db); !slices.Equal(after, before) {
			t.Fatalf("a refresh at the stored time wrote rows:\n got %v\nwant %v", after, before)
		}
		if deltas := tvDeltas(t, db); len(deltas) != 1 {
			t.Fatalf("one change and two repeats published %v", deltas)
		}
		refuse(input.FetchStartedAt.Add(-time.Microsecond))

		// An unchanged newer snapshot still moves the fence.
		older := time.Now()
		time.Sleep(time.Millisecond)
		input.FetchStartedAt = time.Now()
		mustRefresh(t, db, input)
		refuse(older)
	})
}

// Whatever order the writers run in, the latest fetch decides the final state.
func TestRefreshTVSeriesConcurrently(t *testing.T) {
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		mustIngest(t, db, ingestFixture(), true)
		time.Sleep(20 * time.Millisecond)
		base := time.Now().Add(-10 * time.Millisecond)
		const callers = 8
		results := make(chan error, callers)
		for i := range callers {
			go func() {
				input := ingestFixture()
				input.Title, input.FetchStartedAt = "Version "+strconv.Itoa(i), base.Add(time.Duration(i)*time.Microsecond)
				if i%2 == 0 {
					input.Seasons[1].Number, input.Seasons[2].Number = 2, 1
				}
				_, err := RefreshTVSeries(context.WithoutCancel(t.Context()), db, input)
				results <- err
			}()
		}
		applied := 0
		for range callers {
			if err := <-results; err == nil {
				applied++
			} else if !errors.Is(err, model.ErrTVRefreshStale) {
				t.Error(err)
			}
		}
		want := ingestFixture()
		want.Title = "Version 7"
		mustIngest(t, db, want, false)
		if deltas := tvDeltas(t, db); len(deltas) != applied {
			t.Errorf("%d applied refreshes published %d deltas", applied, len(deltas))
		}
	})
}

func TestRefreshTVSeriesPublishesDelta(t *testing.T) {
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		series := mustIngest(t, db, ingestFixture(), true)
		season := func(id string) string { return strconv.FormatInt(tvSeasonRow(t, db, id).ID, 10) }
		episode := func(id int64) string { return strconv.FormatInt(tvEpisode(t, db, id).ID, 10) }
		input := ingestFixture()
		input.Seasons[0].Title = "Extras"                         // 910 is updated.
		input.Seasons[1].Number = 4                               // 911, 930 and 931 are renumbered.
		input.Seasons[1].Episodes = input.Seasons[1].Episodes[:1] // 931 is omitted.
		input.Seasons[1].Episodes[0].Title = "Lamp One"           // 930 is also updated.
		input.Seasons[2].Episodes = append(input.Seasons[2].Episodes, model.TVCatalogEpisode{TVDBID: 941, Number: 2})
		input.Seasons = append(input.Seasons, model.TVCatalogSeason{TVDBID: 913, Number: 3})
		mustRefresh(t, db, input)
		want := TVRefreshDelta{
			Type: TVRefreshedEvent, SeriesID: series.ID,
			Seasons:  TVRefreshRows{Added: []string{season("913")}, Updated: []string{season("910")}, Renumbered: []string{season("911")}},
			Episodes: TVRefreshRows{Added: []string{episode(941)}, Updated: []string{episode(930)}, Renumbered: []string{episode(930), episode(931)}},
		}
		if got := tvDeltas(t, db); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
			t.Fatalf("deltas = %+v, want %+v", got, want)
		}

		// The original language is stored apart from the series row.
		input.OriginalLanguage = "fra"
		mustRefresh(t, db, input)
		if got := tvDeltas(t, db); len(got) != 2 || !got[1].SeriesUpdated || !got[1].Seasons.empty() || !got[1].Episodes.empty() {
			t.Fatalf("deltas = %+v, want one more for the series", got)
		}
	})
}

// The delta and the change commit together or not at all.
func TestRefreshTVSeriesRollsBackWithDelta(t *testing.T) {
	db := openTVTestStore(t)
	mustIngest(t, db, ingestFixture(), true)
	before := catalogRows(t, db)
	failure := errors.New("forced publish failure")
	db.OnPublish = func(context.Context, *store.Tx, *ent.Event) error { return failure }
	input := ingestFixture()
	input.Title, input.FetchStartedAt = "Doomed", time.Now()
	if series, err := RefreshTVSeries(t.Context(), db, input); !errors.Is(err, failure) || series != nil {
		t.Fatalf("got %v, %v, want the publish failure", series, err)
	}
	if after := catalogRows(t, db); !slices.Equal(after, before) || len(tvDeltas(t, db)) != 0 {
		t.Fatalf("a failed publish left changes:\n got %v\nwant %v", after, before)
	}
}
