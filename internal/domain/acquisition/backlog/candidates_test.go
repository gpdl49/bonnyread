package backlog_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/backlog"
	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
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

func TestCandidatesApplyDLD113(t *testing.T) {
	eachEngine(t, func(t *testing.T, c *ent.Client) {
		ctx := t.Context()
		c.RootFolder.Create().SetID("tv").SetPath("/library/tv").SetMediaKind(rootfolder.MediaKindTv).SetMarker(uuid.New()).ExecX(ctx)
		c.RootFolder.Create().SetID("movies").SetPath("/library/movies").SetMediaKind(rootfolder.MediaKindMovie).SetMarker(uuid.New()).ExecX(ctx)
		c.SlotDefinition.Create().SetID("tv-test").SetMediaKind("tv").SetName("Test").SetQualityFamily("video").
			SetScoreDomain("tv").SetDiscriminator("test").ExecX(ctx)
		c.SlotDefinition.Create().SetID("movie-test").SetMediaKind("movie").SetName("Test").SetQualityFamily("video").
			SetScoreDomain("movie").SetDiscriminator("test").ExecX(ctx)
		series := c.Entity.Create().SetKind(entity.KindSeries).SetTitle("Quiet Harbor").SetSortTitle("quiet harbor").
			SetCleanTitle("quietharbor").SetStatus(entity.StatusEnded).SetCatalogState(entity.CatalogStateComplete).SaveX(ctx)
		season := c.Entity.Create().SetKind(entity.KindSeason).SetTitle("Season 1").SetSortTitle("season 1").
			SetCleanTitle("season1").SetNumber(1).SetParentID(series.ID).SetCatalogState(entity.CatalogStateComplete).SaveX(ctx)
		tvTitle := c.Title.Create().SetKind(title.KindSeries).SetMediaKind(title.MediaKindTv).SetSeriesType(title.SeriesTypeStandard).
			SetEntityID(series.ID).SaveX(ctx)
		tvSlot := c.TitleSlot.Create().SetTitleID(tvTitle.ID).SetSlotDefinitionID("tv-test").SetRootFolderID("tv").
			SetPath("Quiet Harbor").SetQualityProfileID(1).SaveX(ctx)
		episode := func(n int, release time.Time) *ent.ItemSlot {
			it := c.Item.Create().SetKind(item.KindEpisode).SetTitle("Episode").SetCleanTitle("episode").SetSortKey(float64(n)).
				SetReleaseAt(release).SetRuntimeMin(30).SetContainerID(season.ID).SetCatalogState(item.CatalogStateComplete).SaveX(ctx)
			c.EpisodeInfo.Create().SetItem(it).SetSeasonID(season.ID).SetSeasonNumber(1).SetEpisodeNumber(n).ExecX(ctx)
			return c.ItemSlot.Create().SetItemID(it.ID).SetTitleSlotID(tvSlot.ID).SetSlotDefinitionID("tv-test").
				SetMonitored(true).SaveX(ctx)
		}
		old := now.Add(-30 * 24 * time.Hour)
		plain := episode(1, old)
		episode(2, now.Add(-2*time.Hour)) // inside the 6 h grace
		busyTV := episode(3, old)
		flaky := episode(4, old)
		acked := episode(5, old)
		searched := episode(6, old)
		target := func(id string, slot *ent.ItemSlot) {
			c.DownloadTarget.Create().SetDownloadID(id).SetItemID(slot.ItemID).SetSlotDefinitionID(slot.SlotDefinitionID).
				SetItemSlotID(slot.ID).ExecX(ctx)
		}
		c.Download.Create().SetID("tv-busy").SetReleaseID("managed:i:busy").
			SetReleaseTitle("Quiet.Harbor.S01E03").SetNzbURL("https://example.invalid/x").SetPhase(download.PhaseDownloading).ExecX(ctx)
		target("tv-busy", busyTV)
		for i, slot := range []*ent.ItemSlot{flaky, flaky, flaky, acked, acked, acked} {
			id := uuid.NewString()
			c.Download.Create().SetID(id).
				SetReleaseID("managed:i:" + uuid.NewString()).SetReleaseTitle("x").SetNzbURL("https://example.invalid/x").
				SetPhase(download.PhaseFailed).SetFailedAt(now.Add(-time.Duration(10+i) * time.Hour)).ExecX(ctx)
			target(id, slot)
		}
		c.SearchLedger.Create().SetItemID(acked.ItemID).SetSlotDefinitionID("tv-test").SetLastSearchedAt(old).
			SetRecurrenceAckAt(now.Add(-time.Hour)).ExecX(ctx)
		c.SearchLedger.Create().SetItemID(searched.ItemID).SetSlotDefinitionID("tv-test").SetLastSearchedAt(now.Add(-time.Hour)).ExecX(ctx)

		movie := func(name string) *ent.ItemSlot {
			it := c.Item.Create().SetKind(item.KindMovie).SetTitle(name).SetCleanTitle(name).SetSortKey(0).
				SetReleaseAt(old).SetCatalogState(item.CatalogStateComplete).SaveX(ctx)
			owner := c.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(it.ID).SaveX(ctx)
			ts := c.TitleSlot.Create().SetTitleID(owner.ID).SetSlotDefinitionID("movie-test").SetRootFolderID("movies").
				SetPath(name).SetQualityProfileID(2).SaveX(ctx)
			return c.ItemSlot.Create().SetItemID(it.ID).SetTitleSlotID(ts.ID).SetSlotDefinitionID("movie-test").
				SetMonitored(true).SetCoverage(itemslot.CoverageNone).SaveX(ctx)
		}
		freeMovie := movie("free")
		busyMovie := movie("busy")
		busyID := uuid.NewString()
		c.Download.Create().SetID(busyID).SetReleaseTitle("Busy.2020").SetReleaseID("r").
			SetNzbURL("https://example.invalid/x").SetPhase(download.PhaseDownloading).ExecX(ctx)
		target(busyID, busyMovie)

		q := &wanted.Queries{Client: c, Now: func() time.Time { return now }}
		rule := backlog.Rule{ID: 1, PostReleaseGrace: 6 * time.Hour, CycleStartedAt: now.Add(-24 * time.Hour)}
		set, err := backlog.Candidates(ctx, arr.Engine{}, c, q, rule, now)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		eligible := map[int64]bool{}
		for _, cand := range set.Candidates {
			ids = append(ids, cand.ItemSlotID)
			eligible[cand.ItemSlotID] = cand.Eligible
		}
		if want := []int64{plain.ID, acked.ID, searched.ID, freeMovie.ID}; !slices.Equal(ids, want) {
			t.Fatalf("candidates = %v, want %v (excluded %+v)", ids, want, set.Excluded)
		}
		if ex := set.Excluded; ex.InFlight != 2 || ex.Grace != 1 || ex.Recurrence != 1 || ex.TotalWanted != 8 {
			t.Errorf("excluded = %+v", ex)
		}
		// Searched since the cycle began: listed but not eligible (DLD-116).
		if !eligible[plain.ID] || eligible[searched.ID] {
			t.Errorf("eligible = %v", eligible)
		}

		rule.MediaKind = "tv"
		rule.Filter = &model.FilterNode{Type: "group", Match: "all", Children: []model.FilterNode{
			{Type: "rule", Field: "series_status", Operator: "is", Value: "ended"},
			{Type: "rule", Field: "last_searched", Operator: "is_empty"},
		}}
		set, err = backlog.Candidates(ctx, arr.Engine{}, c, q, rule, now)
		if err != nil {
			t.Fatal(err)
		}
		if len(set.Candidates) != 1 || set.Candidates[0].ItemSlotID != plain.ID || set.Excluded.Filter != 2 {
			t.Fatalf("filtered = %+v", set)
		}
		rule.Reasons = []string{string(wanted.CutoffUnmet)}
		set, err = backlog.Candidates(ctx, arr.Engine{}, c, q, rule, now)
		if err != nil || len(set.Candidates) != 0 || set.Excluded.Reason != 6 {
			t.Fatalf("cutoff-only = %+v, %v", set, err)
		}
	})
}
