package wanted_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func eachEngine(t *testing.T, test func(*testing.T, *ent.Client)) {
	run := func(t *testing.T, config store.DatabaseConfig) {
		s, err := store.OpenConfigured(t.Context(), t.TempDir(), config, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		test(t, s.Catalog)
	}
	t.Run("sqlite", func(t *testing.T) { run(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { run(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

var now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

type library struct {
	c        *ent.Client
	series   *ent.Entity
	seasons  map[int]*ent.Entity
	tvTitle  *ent.Title
	tvSlot   *ent.TitleSlot
	episodes map[string]*ent.ItemSlot // "s1e1" → slot
}

func at(d time.Duration) *time.Time { t := now.Add(d); return &t }

func seed(t testing.TB, ctx context.Context, c *ent.Client) *library {
	t.Helper()
	c.RootFolder.Create().SetID("tv").SetPath("/library/tv").SetMediaKind(rootfolder.MediaKindTv).SetMarker(uuid.New()).ExecX(ctx)
	c.RootFolder.Create().SetID("movies").SetPath("/library/movies").SetMediaKind(rootfolder.MediaKindMovie).SetMarker(uuid.New()).ExecX(ctx)
	c.SlotDefinition.Create().SetID("tv-test").SetMediaKind("tv").SetName("Test").SetQualityFamily("video").
		SetScoreDomain("tv").SetDiscriminator("test").ExecX(ctx)
	c.SlotDefinition.Create().SetID("movie-test").SetMediaKind("movie").SetName("Test").SetQualityFamily("video").
		SetScoreDomain("movie").SetDiscriminator("test").ExecX(ctx)
	l := &library{c: c, seasons: map[int]*ent.Entity{}, episodes: map[string]*ent.ItemSlot{}}
	l.series = c.Entity.Create().SetKind(entity.KindSeries).SetTitle("Synthetic Show").SetSortTitle("synthetic show").
		SetCleanTitle("syntheticshow").SetCatalogState(entity.CatalogStateComplete).SaveX(ctx)
	for _, n := range []int{0, 1} {
		l.seasons[n] = c.Entity.Create().SetKind(entity.KindSeason).SetTitle("Season").SetSortTitle("season").
			SetCleanTitle("season").SetNumber(n).SetParentID(l.series.ID).SetCatalogState(entity.CatalogStateComplete).SaveX(ctx)
	}
	l.tvTitle = c.Title.Create().SetKind(title.KindSeries).SetMediaKind(title.MediaKindTv).SetSeriesType(title.SeriesTypeStandard).
		SetEntityID(l.series.ID).SaveX(ctx)
	l.tvSlot = c.TitleSlot.Create().SetTitleID(l.tvTitle.ID).SetSlotDefinitionID("tv-test").SetRootFolderID("tv").
		SetPath("Synthetic Show").SetQualityProfileID(1).SaveX(ctx)
	return l
}

func (l *library) episode(t *testing.T, ctx context.Context, season, number int, release *time.Time, runtime int, monitored bool, coverage itemslot.Coverage) *ent.ItemSlot {
	t.Helper()
	it := l.c.Item.Create().SetKind(item.KindEpisode).SetTitle("Episode").SetCleanTitle("episode").SetSortKey(float64(number)).
		SetNillableReleaseAt(release).SetRuntimeMin(runtime).SetContainerID(l.seasons[season].ID).
		SetCatalogState(item.CatalogStateComplete).SaveX(ctx)
	l.c.EpisodeInfo.Create().SetItem(it).SetSeasonID(l.seasons[season].ID).SetSeasonNumber(season).SetEpisodeNumber(number).ExecX(ctx)
	slot := l.c.ItemSlot.Create().SetItemID(it.ID).SetTitleSlotID(l.tvSlot.ID).SetSlotDefinitionID("tv-test").
		SetMonitored(monitored).SetCoverage(coverage).SaveX(ctx)
	l.episodes[string(rune('a'+season))+string(rune('0'+number))] = slot
	return slot
}

func (l *library) movie(t *testing.T, ctx context.Context, name string, release *time.Time, coverage itemslot.Coverage) *ent.ItemSlot {
	t.Helper()
	it := l.c.Item.Create().SetKind(item.KindMovie).SetTitle(name).SetCleanTitle(name).SetSortKey(0).
		SetNillableReleaseAt(release).SetCatalogState(item.CatalogStateComplete).SaveX(ctx)
	owner := l.c.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(it.ID).SaveX(ctx)
	ts := l.c.TitleSlot.Create().SetTitleID(owner.ID).SetSlotDefinitionID("movie-test").SetRootFolderID("movies").
		SetPath(name).SetQualityProfileID(2).SaveX(ctx)
	return l.c.ItemSlot.Create().SetItemID(it.ID).SetTitleSlotID(ts.ID).SetSlotDefinitionID("movie-test").
		SetMonitored(true).SetCoverage(coverage).SaveX(ctx)
}

func ids(page wanted.Page) []int64 {
	out := []int64{}
	for _, row := range page.Items {
		out = append(out, row.ItemSlotID)
	}
	return out
}

func TestMissingFollowsDOM088(t *testing.T) {
	eachEngine(t, func(t *testing.T, c *ent.Client) {
		ctx := t.Context()
		l := seed(t, ctx, c)
		aired := l.episode(t, ctx, 1, 1, at(-48*time.Hour), 45, true, itemslot.CoverageNone)
		partial := l.episode(t, ctx, 1, 2, at(-24*time.Hour), 45, true, itemslot.CoveragePartial)
		l.episode(t, ctx, 1, 3, at(-48*time.Hour), 45, true, itemslot.CoverageComplete) // covered
		l.episode(t, ctx, 1, 4, at(-48*time.Hour), 45, false, itemslot.CoverageNone)    // unmonitored
		l.episode(t, ctx, 1, 5, at(-30*time.Minute), 45, true, itemslot.CoverageNone)   // still airing (O2)
		l.episode(t, ctx, 1, 6, nil, 45, true, itemslot.CoverageNone)                   // no air date
		special := l.episode(t, ctx, 0, 1, at(-48*time.Hour), 45, true, itemslot.CoverageNone)
		released := l.movie(t, ctx, "released", at(-400*24*time.Hour), itemslot.CoverageNone)
		l.movie(t, ctx, "future", at(400*24*time.Hour), itemslot.CoverageNone)
		l.movie(t, ctx, "owned", at(-400*24*time.Hour), itemslot.CoverageComplete)

		q := &wanted.Queries{Client: c, Now: func() time.Time { return now }}
		page, err := q.Missing(ctx, wanted.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		// A hand-monitored special without include_specials is not missing (DOM-054).
		if got, want := ids(page), []int64{aired.ID, partial.ID, released.ID}; !slices.Equal(got, want) {
			t.Fatalf("missing = %v, want %v", got, want)
		}
		row := page.Items[0]
		if row.SeriesID != l.series.ID || row.SeriesTitle != "Synthetic Show" || *row.SeasonNumber != 1 ||
			*row.EpisodeNumber != 1 || row.Reasons[0] != wanted.Missing || row.ReleasedAt == nil {
			t.Errorf("row = %+v", row)
		}

		page, err = q.Missing(ctx, wanted.Filter{MediaKind: "tv"})
		if err != nil || !slices.Equal(ids(page), []int64{aired.ID, partial.ID}) {
			t.Fatalf("tv missing = %v, %v", ids(page), err)
		}

		// include_specials brings season 0 in (DOM-053).
		c.Title.UpdateOneID(l.tvTitle.ID).SetIncludeSpecials(true).ExecX(ctx)
		page, err = q.Missing(ctx, wanted.Filter{TitleID: l.tvTitle.ID})
		if err != nil || !slices.Equal(ids(page), []int64{aired.ID, partial.ID, special.ID}) {
			t.Fatalf("with specials = %v, %v", ids(page), err)
		}

		// A paused TitleSlot excludes every ItemSlot (DOM-086, O1).
		c.TitleSlot.UpdateOneID(l.tvSlot.ID).SetMonitored(false).ExecX(ctx)
		page, err = q.Missing(ctx, wanted.Filter{MediaKind: "tv"})
		if err != nil || len(page.Items) != 0 {
			t.Fatalf("paused = %v, %v", ids(page), err)
		}

		// The availability delay shifts movies (DOM-089).
		q.MovieAvailabilityDelay = 800 * 24 * time.Hour
		page, err = q.Missing(ctx, wanted.Filter{MediaKind: "movie"})
		if err != nil || len(page.Items) != 0 {
			t.Fatalf("delayed movies = %v, %v", ids(page), err)
		}
	})
}

func TestPagingAndCursor(t *testing.T) {
	eachEngine(t, func(t *testing.T, c *ent.Client) {
		ctx := t.Context()
		l := seed(t, ctx, c)
		var want []int64
		for n := 1; n <= 5; n++ {
			want = append(want, l.episode(t, ctx, 1, n, at(-48*time.Hour), 30, true, itemslot.CoverageNone).ID)
		}
		q := &wanted.Queries{Client: c, Now: func() time.Time { return now }}
		var got []int64
		cursor := ""
		for range 4 {
			page, err := q.Missing(ctx, wanted.Filter{Limit: 2, Cursor: cursor})
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, ids(page)...)
			if cursor = page.NextCursor; cursor == "" {
				break
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("paged = %v, want %v", got, want)
		}
		first, _ := q.Missing(ctx, wanted.Filter{Limit: 2})
		if _, err := q.CutoffUnmet(ctx, wanted.Filter{Cursor: first.NextCursor}); err != wanted.ErrCursor {
			t.Errorf("foreign cursor err = %v", err)
		}
		if _, err := q.Missing(ctx, wanted.Filter{MediaKind: "movie", Cursor: first.NextCursor}); err != wanted.ErrCursor {
			t.Errorf("other filter cursor err = %v", err)
		}
	})
}

func TestCutoffUnmetAndWanted(t *testing.T) {
	eachEngine(t, func(t *testing.T, c *ent.Client) {
		ctx := t.Context()
		l := seed(t, ctx, c)
		low := l.episode(t, ctx, 1, 1, at(-48*time.Hour), 30, true, itemslot.CoverageComplete)
		cf := l.episode(t, ctx, 1, 2, at(-48*time.Hour), 30, true, itemslot.CoverageComplete)
		l.episode(t, ctx, 1, 3, at(-48*time.Hour), 30, true, itemslot.CoverageComplete) // at cutoff
		l.episode(t, ctx, 1, 4, at(-48*time.Hour), 30, false, itemslot.CoverageComplete)
		missing := l.episode(t, ctx, 1, 5, at(-48*time.Hour), 30, true, itemslot.CoverageNone)
		held := l.episode(t, ctx, 1, 6, at(-48*time.Hour), 30, true, itemslot.CoverageNone)
		c.ItemSlot.UpdateOneID(held.ID).SetSearchHold(true).ExecX(ctx)
		heldUpgrade := l.episode(t, ctx, 1, 7, at(-48*time.Hour), 30, true, itemslot.CoverageComplete)
		c.ItemSlot.UpdateOneID(heldUpgrade.ID).SetSearchHold(true).ExecX(ctx)

		q := &wanted.Queries{Client: c, Now: func() time.Time { return now }}
		if page, err := q.CutoffUnmet(ctx, wanted.Filter{}); err != nil || len(page.Items) != 0 {
			t.Fatalf("without evaluator = %v, %v", ids(page), err)
		}
		q.Cutoff = func(_ context.Context, rows []wanted.Row) (map[int64]wanted.Cutoff, error) {
			result := make(map[int64]wanted.Cutoff)
			for _, row := range rows {
				if row.QualityProfileID != 1 {
					t.Errorf("profile = %d", row.QualityProfileID)
				}
				result[row.ItemSlotID] = wanted.Cutoff{Quality: row.ItemSlotID == low.ID || row.ItemSlotID == heldUpgrade.ID, Format: row.ItemSlotID == cf.ID}
			}
			return result, nil
		}
		page, err := q.CutoffUnmet(ctx, wanted.Filter{})
		if err != nil || !slices.Equal(ids(page), []int64{low.ID, cf.ID}) {
			t.Fatalf("cutoff = %v, %v", ids(page), err)
		}
		if page.Items[0].Reasons[0] != wanted.CutoffUnmet || page.Items[1].Reasons[0] != wanted.FormatBelowCutoff {
			t.Errorf("reasons = %v %v", page.Items[0].Reasons, page.Items[1].Reasons)
		}
		page, err = q.Wanted(ctx, wanted.Filter{})
		if err != nil || !slices.Equal(ids(page), []int64{low.ID, cf.ID, missing.ID}) {
			t.Fatalf("wanted = %v, %v", ids(page), err)
		}
	})
}

func TestAvailability(t *testing.T) {
	eachEngine(t, func(t *testing.T, c *ent.Client) {
		ctx := t.Context()
		l := seed(t, ctx, c)
		l.episode(t, ctx, 1, 1, at(-48*time.Hour), 30, true, itemslot.CoverageComplete)
		l.episode(t, ctx, 1, 2, at(-48*time.Hour), 30, true, itemslot.CoverageNone)
		l.episode(t, ctx, 1, 3, at(72*time.Hour), 30, true, itemslot.CoverageNone)
		l.episode(t, ctx, 0, 1, at(-48*time.Hour), 30, false, itemslot.CoverageComplete)
		q := &wanted.Queries{Client: c, Now: func() time.Time { return now }}
		check := func(target wanted.Target, want wanted.Availability) {
			t.Helper()
			got, err := q.Availability(ctx, target)
			if err != nil || got != want {
				t.Errorf("availability(%+v) = %+v, %v; want %+v", target, got, err, want)
			}
		}
		series := wanted.Target{EntityID: l.series.ID, SlotDefinitionID: "tv-test"}
		check(series, wanted.Availability{Total: 3, Released: 2, Covered: 1, Status: wanted.StatusPartial})
		yes := true
		withSpecials := series
		withSpecials.IncludeSpecials = &yes
		check(withSpecials, wanted.Availability{Total: 4, Released: 3, Covered: 2, Status: wanted.StatusPartial})
		c.ItemSlot.UpdateOne(l.episodes["b2"]).SetCoverage(itemslot.CoverageComplete).ExecX(ctx)
		check(series, wanted.Availability{Total: 3, Released: 2, Covered: 2, Status: wanted.StatusCaughtUp})
		c.Item.UpdateOneID(l.episodes["b2"].ItemID).SetReleaseAt(now.Add(48 * time.Hour)).ExecX(ctx)
		check(series, wanted.Availability{Total: 3, Released: 1, Covered: 2, Status: wanted.StatusCaughtUp})
		scoped := series
		scoped.Scope = []int64{l.seasons[0].ID}
		check(scoped, wanted.Availability{Status: wanted.StatusNone})
		scoped.IncludeSpecials = &yes
		check(scoped, wanted.Availability{Total: 1, Released: 1, Covered: 1, Status: wanted.StatusComplete})
		owned := l.movie(t, ctx, "owned", at(-48*time.Hour), itemslot.CoverageComplete)
		check(wanted.Target{ItemID: owned.ItemID, SlotDefinitionID: "movie-test"},
			wanted.Availability{Total: 1, Released: 1, Covered: 1, Status: wanted.StatusComplete})
		if _, err := q.Availability(ctx, wanted.Target{SlotDefinitionID: "tv-test"}); err != wanted.ErrTarget {
			t.Errorf("empty target err = %v", err)
		}
	})
}
