package catalog

import (
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"

	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

// dailyFixtures is an invented year-numbered TVDB series shaped like the v4
// documentation: season 2025 has `full` episodes, one per day from January 1,
// and season 2026 has three. Season 0 holds one special.
func dailyFixtures(full int) map[string]string {
	const series = `{"data":{"id":202,"name":"The Evening Ledger","year":"2025","firstAired":"2025-01-01",
"airsTime":"23:30","originalCountry":"usa","originalLanguage":"eng","defaultSeasonType":1,
"seasons":[{"id":320,"number":0,"type":{"id":1,"type":"official"}},
 {"id":325,"number":2025,"type":{"id":1,"type":"official"}},
 {"id":326,"number":2026,"type":{"id":1,"type":"official"}}]}}`
	episodes := []string{`{"id":9000,"seriesId":202,"name":"Election Special","seasonNumber":0,"number":1,"aired":"2025-11-04"}`}
	day := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	for n := 1; n <= full; n++ {
		episodes = append(episodes, fmt.Sprintf(`{"id":%d,"seriesId":202,"name":"Ledger %d","seasonNumber":2025,"number":%d,"aired":%q}`,
			10000+n, n, n, day.AddDate(0, 0, n-1).Format(time.DateOnly)))
	}
	for n := 1; n <= 3; n++ {
		episodes = append(episodes, fmt.Sprintf(`{"id":%d,"seriesId":202,"name":"Ledger 2026-%d","seasonNumber":2026,"number":%d,"aired":"2026-01-0%d"}`,
			20000+n, n, n, n))
	}
	return map[string]string{
		"/v4/series/202/extended":                series,
		"/v4/series/202/episodes/default?page=0": `{"data":{"series":{"id":202},"episodes":[` + strings.Join(episodes, ",") + `]}}`,
	}
}

func assembleDaily(t *testing.T, full int) tvassemble.Snapshot {
	t.Helper()
	snapshot, err := assembleSeries(t, dailyFixtures(full), 202)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func suggestionOf(t *testing.T, db *store.Store, seriesID int64) (seriesinfo.SuggestedSeriesType, *seriesinfo.SuggestedSeriesTypeOrigin) {
	t.Helper()
	info, err := db.Catalog.SeriesInfo.Get(t.Context(), seriesID)
	if err != nil {
		t.Fatal(err)
	}
	return info.SuggestedSeriesType, info.SuggestedSeriesTypeOrigin
}

// choose records the user's series type choice as the API does.
func choose(t *testing.T, db *store.Store, seriesID int64, choice title.SeriesType) {
	t.Helper()
	if err := db.Transact(t.Context(), func(tx *store.Tx) error {
		_, err := SetTVSeriesType(t.Context(), tx, seriesID, choice)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestDailySeriesTypeSuggestion follows a year-numbered TVDB series from
// ingest through refresh. The heuristic suggests daily, the suggestion follows
// upstream, and a Title's series type changes only by explicit choice.
func TestDailySeriesTypeSuggestion(t *testing.T) {
	ctx := t.Context()
	db := openStore(t)

	// The Lantern Cartographers has numbered seasons and stays standard.
	standard, err := assemble(t, fixtures())
	if err != nil {
		t.Fatal(err)
	}
	lantern, _, err := ingestAssembled(ctx, db, standard)
	if err != nil {
		t.Fatal(err)
	}
	if kind, origin := suggestionOf(t, db, lantern.ID); kind != seriesinfo.SuggestedSeriesTypeStandard || origin != nil {
		t.Fatalf("numbered seasons suggested %s (%v)", kind, origin)
	}

	series, created, err := ingestAssembled(ctx, db, assembleDaily(t, 101))
	if err != nil || !created {
		t.Fatalf("ingest: created %v (%v)", created, err)
	}
	kind, origin := suggestionOf(t, db, series.ID)
	if kind != seriesinfo.SuggestedSeriesTypeDaily || origin == nil || *origin != seriesinfo.SuggestedSeriesTypeOriginDailyHeuristic {
		t.Fatalf("year-numbered series suggested %s (%v)", kind, origin)
	}

	// Creating a Title without a choice keeps the standard fallback.
	implicit, err := db.CreateTVTitle(ctx, store.TVTitleInput{SeriesID: series.ID})
	if err != nil {
		t.Fatal(err)
	}
	if implicit.SeriesType == nil || *implicit.SeriesType != title.SeriesTypeStandard {
		t.Fatalf("implicit Title type = %v, want standard", implicit.SeriesType)
	}

	// Upstream drops to 100 episodes: the suggestion falls back to standard and
	// the Title, still standard, is untouched.
	if _, err := refreshAssembled(ctx, db, assembleDaily(t, 100), time.Now()); err != nil {
		t.Fatal(err)
	}
	if kind, origin := suggestionOf(t, db, series.ID); kind != seriesinfo.SuggestedSeriesTypeStandard || origin != nil {
		t.Fatalf("refreshed suggestion = %s (%v), want standard", kind, origin)
	}

	// The user chooses daily; refresh changes only the suggestion.
	choose(t, db, series.ID, title.SeriesTypeDaily)
	before, err := db.Catalog.Title.Get(ctx, implicit.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i, full := range []int{120, 100, 120} {
		if _, err := refreshAssembled(ctx, db, assembleDaily(t, full), time.Now()); err != nil {
			t.Fatal(err)
		}
		after, err := db.Catalog.Title.Get(ctx, implicit.ID)
		if err != nil || *after.SeriesType != title.SeriesTypeDaily || !after.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatalf("refresh %d changed the user's Title: %v (%v)", i, after, err)
		}
	}
	if kind, _ := suggestionOf(t, db, series.ID); kind != seriesinfo.SuggestedSeriesTypeDaily {
		t.Fatalf("suggestion after the last refresh = %s", kind)
	}

	// A user's standard choice also survives a daily suggestion.
	choose(t, db, series.ID, title.SeriesTypeStandard)
	if _, err := refreshAssembled(ctx, db, assembleDaily(t, 130), time.Now()); err != nil {
		t.Fatal(err)
	}
	if after := db.Catalog.Title.GetX(ctx, implicit.ID); *after.SeriesType != title.SeriesTypeStandard {
		t.Fatalf("refresh replaced the user's standard choice with %s", *after.SeriesType)
	}
}

// TestRefreshKeepsForeignSuggestion checks that refresh replaces only the
// standard fallback and heuristic suggestions.
func TestRefreshKeepsForeignSuggestion(t *testing.T) {
	ctx := t.Context()
	db := openStore(t)
	series, _, err := ingestAssembled(ctx, db, assembleDaily(t, 101))
	if err != nil {
		t.Fatal(err)
	}
	// A suggestion without the heuristic origin, such as one written by a
	// future dataset import, is not the heuristic's to change.
	if err := db.Catalog.SeriesInfo.UpdateOneID(series.ID).SetSuggestedSeriesType(seriesinfo.SuggestedSeriesTypeAnime).
		ClearSuggestedSeriesTypeOrigin().Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := refreshAssembled(ctx, db, assembleDaily(t, 101), time.Now()); err != nil {
		t.Fatal(err)
	}
	if kind, origin := suggestionOf(t, db, series.ID); kind != seriesinfo.SuggestedSeriesTypeAnime || origin != nil {
		t.Fatalf("refresh replaced a foreign suggestion with %s (%v)", kind, origin)
	}
}
