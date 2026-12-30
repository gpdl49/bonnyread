package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/bundled"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// Integration fixtures replace the bundled snapshot and schema endpoints.
var loadBundledSnapshot = bundled.Load
var pcdSchemaURL, pcdExtensionURL = pcd.UpstreamSchemaURL, pcd.ExtensionSchemaURL

func (app *App) newProfileService(seedDefaults bool) *profiles.Service {
	movieSearch := app.movieSearch()
	return profiles.New(app.store, app.pcdRepository(), app.auditTransact, app.newCutoffFunc, profiles.Sources{
		LoadSnapshot: func() (*bundled.Snapshot, bool, error) { return loadBundledSnapshot() },
		SchemaURL:    func() string { return pcdSchemaURL },
		ExtensionURL: func() string { return pcdExtensionURL },
	}, profiles.HoldResolvers{Movie: movieSearch.ResolveHolds, TV: app.tvSearch().ResolveHolds, Slots: movieSearch.ResolveSlotHolds}, seedDefaults)
}

// Worker and adapter fixtures may supply only a store and a parser.
func (app *App) profileService() *profiles.Service {
	if app.profiles != nil {
		return app.profiles
	}
	return app.newProfileService(false)
}

// R8 moves this TV adapter with the TV slot workflow.
func (app *App) projectTVProfile(ctx context.Context, tx *store.Tx, slotDefinitionID string, profileID int64) error {

	if err := tx.Catalog.TitleSlot.Update().Where(titleslot.SlotDefinitionIDEQ(slotDefinitionID)).
		SetQualityProfileID(profileID).Exec(ctx); err != nil {
		return err
	}
	// Holds of the slot are re-evaluated under the new profile (EVL-079).
	return app.tvSearch().ResolveHolds(ctx, tx, tx.Catalog.PendingGrab.Query().Where(pendinggrab.SlotEQ(slotDefinitionID)))

}
