package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"

	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestSetTVEpisodeMonitoring(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testTVMonitoring(t, openTVTestStore(t)) })
	t.Run("postgres", func(t *testing.T) {
		db, err := store.OpenConfigured(t.Context(), t.TempDir(), store.PostgreSQL(storetest.PostgresDSN(t)), store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		testTVMonitoring(t, db)
	})
}

func testTVMonitoring(t *testing.T, db *store.Store) {
	ctx := t.Context()
	series := mustIngest(t, db, ingestFixture(), true)
	first, err := db.TVEpisodeByTVDBID(ctx, 930)
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.TVEpisodeByTVDBID(ctx, 931)
	if err != nil {
		t.Fatal(err)
	}
	const slotID, rootID = "tv-monitor-hd", "tv-monitor-root"
	if err := db.Catalog.SlotDefinition.Create().SetID(slotID).SetName("TV Monitor HD").
		SetMediaKind(slotdefinition.MediaKindTv).SetQualityFamily(slotdefinition.QualityFamilyVideo).
		SetScoreDomain("tv").SetDiscriminator("HD").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.RootFolder.Create().SetID(rootID).SetPath("/fixtures/monitor-tv").
		SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).SetSlotDefinitionID(slotID).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	profile, err := db.Catalog.QualityProfile.Create().SetName("TV Monitor HD").SetMediaKind(qualityprofile.MediaKindTv).
		SetItems([]model.QualityProfileItem{}).SetCutoff("fixture").Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	input := model.TVMonitoringInput{SeriesID: series.ID, EpisodeID: first.ID, QualityProfileID: profile.ID,
		RootFolderID: rootID, SlotDefinitionID: slotID, Path: "The Paper Lighthouse"}
	set := func(input model.TVMonitoringInput) (row *ent.ItemSlot, changed bool, err error) {
		err = db.Transact(ctx, func(tx *store.Tx) error {
			row, changed, err = SetTVEpisodeMonitoring(ctx, tx, input)
			return err
		})
		return row, changed, err
	}
	if row, changed, err := set(input); err != nil || changed || row != nil {
		t.Fatalf("turning off an absent slot: %v, changed %t, %v", row, changed, err)
	}
	input.Monitored = true
	for _, tc := range []struct {
		mutate func(*model.TVMonitoringInput)
		want   error
	}{
		{func(in *model.TVMonitoringInput) { in.SeriesID++ }, model.ErrTVEpisodeNotInSeries},
		{func(in *model.TVMonitoringInput) { in.Path = "../Outside" }, model.ErrTVMonitoringPathInvalid},
		{func(in *model.TVMonitoringInput) { in.RootFolderID = "unknown" }, model.ErrTVMonitoringRootUnavailable},
		{func(in *model.TVMonitoringInput) { in.QualityProfileID++ }, model.ErrTVMonitoringProfileUnavailable},
		{func(in *model.TVMonitoringInput) { in.SlotDefinitionID = "wrong" }, store.ErrTVRootSlotMismatch},
	} {
		invalid := input
		tc.mutate(&invalid)
		if row, changed, err := set(invalid); !errors.Is(err, tc.want) || changed || row != nil {
			t.Fatalf("invalid monitoring input: %v, changed %t, error %v, want %v", row, changed, err, tc.want)
		}
	}
	if count, err := db.Catalog.Title.Query().Count(ctx); err != nil || count != 0 {
		t.Fatalf("unexpected library titles after invalid input: %d (%v)", count, err)
	}
	rollback := errors.New("reject transaction")
	if err := db.Transact(ctx, func(tx *store.Tx) error {
		if _, _, err := SetTVEpisodeMonitoring(ctx, tx, input); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if count, err := db.Catalog.ItemSlot.Query().Count(ctx); err != nil || count != 0 {
		t.Fatalf("monitoring escaped a rolled-back transaction: %d (%v)", count, err)
	}
	initial, changed, err := set(input)
	if err != nil || !changed || initial == nil || !initial.Monitored || initial.Coverage != itemslot.CoverageNone || initial.Version != 1 {
		t.Fatalf("initial monitoring: %v, changed %t, %v", initial, changed, err)
	}
	if err := db.Catalog.TitleSlot.UpdateOneID(initial.TitleSlotID).SetMonitored(false).SetPath("Operator-selected path").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.ItemSlot.UpdateOneID(initial.ID).SetCoverage(itemslot.CoveragePartial).AddVersion(1).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if same, changed, err := set(input); err != nil || changed || same.ID != initial.ID || same.Version != 2 {
		t.Fatalf("idempotent monitoring: %v, changed %t, %v", same, changed, err)
	}
	setReadOnly := func(readOnly bool) {
		t.Helper()
		if _, err := db.State.DB.ExecContext(ctx, store.Bind(db.IsPostgres(), "UPDATE root_folders SET read_only = ? WHERE id = ?"), readOnly, rootID); err != nil {
			t.Fatal(err)
		}
	}
	setReadOnly(true)
	input.Monitored = false
	if off, changed, err := set(input); err != nil || !changed || off.Monitored || off.Version != 3 || off.Coverage != itemslot.CoveragePartial {
		t.Fatalf("unmonitoring: %v, changed %t, %v", off, changed, err)
	}
	input.Monitored = true
	if _, _, err := set(input); !errors.Is(err, model.ErrTVMonitoringRootUnavailable) {
		t.Fatalf("allowed monitoring with read-only placement: %v", err)
	}
	setReadOnly(false)
	input.EpisodeID, input.RootFolderID, input.QualityProfileID, input.Path = second.ID, "ignored", 0, "../ignored"
	if next, changed, err := set(input); err != nil || !changed || next.TitleSlotID != initial.TitleSlotID || next.Version != 1 {
		t.Fatalf("monitoring the next episode: %v, changed %t, %v", next, changed, err)
	}
	placement, err := db.Catalog.TitleSlot.Get(ctx, initial.TitleSlotID)
	if err != nil || placement.RootFolderID != rootID || placement.QualityProfileID != profile.ID || placement.Monitored || placement.Path != "Operator-selected path" {
		t.Fatalf("monitoring overwrote series placement: %v, %v", placement, err)
	}
	if err := db.Catalog.ItemSlot.Create().SetItemID(first.ID).SetTitleSlotID(initial.TitleSlotID).
		SetSlotDefinitionID(slotID).Exec(ctx); !ent.IsConstraintError(err) {
		t.Fatalf("duplicate item slot: %v", err)
	}
}
