package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/profiles"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/bundled"
)

// Integration fixtures replace the bundled snapshot and schema endpoints.
var loadBundledSnapshot = bundled.Load
var pcdSchemaURL, pcdExtensionURL = pcd.UpstreamSchemaURL, pcd.ExtensionSchemaURL

func (app *App) newProfileService(seedDefaults bool) *profiles.Service {
	return profiles.New(app.store, app.pcdRepository(), app.auditTransact, app.newCutoffFunc, profiles.Sources{
		LoadSnapshot: func() (*bundled.Snapshot, bool, error) { return loadBundledSnapshot() },
		SchemaURL:    func() string { return pcdSchemaURL },
		ExtensionURL: func() string { return pcdExtensionURL },
	}, profiles.HoldResolvers{Movie: app.resolveMovieHolds, TV: app.resolveTVHolds, Slots: app.resolveSlotHolds}, seedDefaults)
}

// Worker and adapter fixtures may supply only a store and a parser.
func (app *App) profileService() *profiles.Service {
	if app.profiles != nil {
		return app.profiles
	}
	return app.newProfileService(false)
}
