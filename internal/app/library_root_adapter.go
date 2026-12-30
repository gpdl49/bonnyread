package app

import (
	"context"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

var _ httpapi.RootFolderBackend = (*App)(nil)

// rootService binds the root owner to this app's current paths, including in
// fixtures that assemble an App directly. Every binding uses the same state.
func (app *App) rootService() *libraryroots.Service {
	return libraryroots.New(app.store, &app.rootMu, app.downloadDir, app.stateDir, availableDirectoryBytes,
		app.refreshWatchers, func(ctx context.Context, tx *store.Tx, updated *ent.RootFolder) error {
			scheme, err := namingsvc.MovieRootScheme(ctx, tx.Catalog, updated)
			if err != nil {
				return err
			}
			return namingsvc.PublishNaming(ctx, tx, namingsvc.AssignmentUpdated, scheme)
		})
}

func rootBootstrapConfig(config Config) libraryroots.BootstrapConfig {
	return libraryroots.BootstrapConfig{
		LibraryDir: config.LibraryDir, TVLibraryDir: config.TVLibraryDir, AdoptionRoots: config.AdoptionRoots,
		DownloadDir: config.DownloadDir, StateDir: config.StateDir,
	}
}

// R8d composes the root hooks. R8c owns the remaining TV implementation.
func (app *App) setupRootFolders(ctx context.Context, config Config) error {
	err := app.rootService().Setup(ctx, rootBootstrapConfig(config), libraryroots.BootstrapHooks{
		SetupTVRoot: app.setupTVMonitoringRoot,
		EnsureMovieSlot: func(ctx context.Context, tx *store.Tx) error {
			_, err := moviecatalog.EnsureMovieRequestSlot(ctx, tx, Slot)
			return err
		},
		EnsureTVSlot: app.ensureTVRequestSlot, TVMonitoringRootID: tvMonitoringRootID,
	})
	return httpapi.RootProblem(err)
}

func (app *App) ListRootFolders(ctx context.Context) (gen.RootFolders, error) {
	views, err := app.rootService().ListRootFolders(ctx)
	result := gen.RootFolders{Roots: make([]gen.RootFolderResource, 0, len(views))}
	for _, view := range views {
		result.Roots = append(result.Roots, httpapi.RootFolderToWire(view))
	}
	return result, httpapi.RootProblem(err)
}

func (app *App) GetRootFolder(ctx context.Context, id string) (gen.RootFolderResource, error) {
	view, err := app.rootService().GetRootFolder(ctx, id)
	return httpapi.RootFolderToWire(view), httpapi.RootProblem(err)
}

func (app *App) CreateRootFolder(ctx context.Context, input gen.RootFolderCreateInput) (gen.RootFolderResource, error) {
	view, err := app.rootService().CreateRootFolder(ctx, libraryroots.CreateInput{
		Kind: rootfolder.MediaKind(input.Kind), Path: input.Path, ReadOnly: input.ReadOnly,
		DefaultNamingSchemeID: input.DefaultNamingSchemeId,
	})
	return httpapi.RootFolderToWire(view), httpapi.RootProblem(err)
}

func (app *App) ReplaceRootFolder(ctx context.Context, id, tag string, input gen.RootFolderUpdateInput) (gen.RootFolderResource, error) {
	view, err := app.rootService().ReplaceRootFolder(ctx, id, tag, libraryroots.UpdateInput{
		Path: input.Path, DefaultNamingSchemeID: input.DefaultNamingSchemeId,
		Scan: (*libraryroots.ScanSettingsInput)(input.Scan),
	})
	return httpapi.RootFolderToWire(view), httpapi.RootProblem(err)
}

func (app *App) DeleteRootFolder(ctx context.Context, id, tag string) error {
	return httpapi.RootProblem(app.rootService().DeleteRootFolder(ctx, id, tag))
}

// This kind-facing projection retains the app's filesystem fixture hook.
func inspectRoot(row *ent.RootFolder) (gen.RootFolderIssueReason, *int64) {
	reason, free := libraryroots.InspectRoot(row, availableDirectoryBytes)
	return gen.RootFolderIssueReason(reason), free
}
