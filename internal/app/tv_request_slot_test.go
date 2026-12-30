package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// An installation from before the default flag has the built-in slot unmarked.
func TestTVRequestSlotBackfill(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := newTVImportFixture(t, config)
		c := f.app.store.Catalog
		start := func() {
			t.Helper()
			if err := f.app.tvMonitoringRoot().SetupMonitoringRoot(ctx, f.library); err != nil {
				t.Fatal(err)
			}
			if err := f.app.tvMonitoringRoot().EnsureRequestSlot(ctx); err != nil {
				t.Fatal(err)
			}
		}
		slot := func(id string, kind slotdefinition.MediaKind, isDefault bool) {
			c.SlotDefinition.Create().SetID(id).SetName(id).SetMediaKind(kind).SetQualityFamily("video").SetScoreDomain(string(kind)).SetDiscriminator(id).SetDefaultForRequests(isDefault).SaveX(ctx)
		}
		builtIn := c.SlotDefinition.GetX(ctx, tv.MonitoringSlotID)
		if !builtIn.DefaultForRequests {
			t.Fatal("a new installation has no default TV request slot")
		}
		start()
		if again := c.SlotDefinition.GetX(ctx, tv.MonitoringSlotID); !again.UpdatedAt.Equal(builtIn.UpdatedAt) {
			t.Fatal("restart rewrote the default slot")
		}

		// Upgraded: another kind's default and an unmarked TV slot do not matter.
		unmark := func() { c.SlotDefinition.UpdateOneID(tv.MonitoringSlotID).SetDefaultForRequests(false).ExecX(ctx) }
		unmark()
		slot("tv-uhd", "tv", false)
		// Startup marks the built-in movie slot; another movie default replaces it.
		c.SlotDefinition.Update().Where(slotdefinition.MediaKindEQ(slotdefinition.MediaKindMovie)).SetDefaultForRequests(false).ExecX(ctx)
		slot("movie-hd", "movie", true)
		start()
		if !c.SlotDefinition.GetX(ctx, tv.MonitoringSlotID).DefaultForRequests || c.SlotDefinition.GetX(ctx, "tv-uhd").DefaultForRequests || !c.SlotDefinition.GetX(ctx, "movie-hd").DefaultForRequests {
			t.Fatal("unexpected default slots after the upgrade")
		}

		// An explicit default elsewhere wins.
		unmark()
		c.SlotDefinition.UpdateOneID("tv-uhd").SetDefaultForRequests(true).ExecX(ctx)
		start()
		if c.SlotDefinition.GetX(ctx, tv.MonitoringSlotID).DefaultForRequests || !c.SlotDefinition.GetX(ctx, "tv-uhd").DefaultForRequests {
			t.Fatal("the backfill replaced an explicit default")
		}
	})
}
