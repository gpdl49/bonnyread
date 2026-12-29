package app

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

var _ httpapi.RootFolderBackend = (*App)(nil)

func movieRoots(catalog *ent.Client) *ent.RootFolderQuery {
	return catalog.RootFolder.Query().Where(rootfolder.MediaKindEQ(rootfolder.MediaKindMovie))
}

func defaultMovieRoot(ctx context.Context, catalog *ent.Client) (*ent.RootFolder, error) {
	return movieRoots(catalog).Where(rootfolder.DefaultImportEQ(true)).Only(ctx)
}

func getMovieRoot(ctx context.Context, catalog *ent.Client, id string) (*ent.RootFolder, error) {
	row, err := movieRoots(catalog).Where(rootfolder.IDEQ(id)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "Movie root folder not found.")
	}
	return row, err
}

func (app *App) ListRootFolders(ctx context.Context) (gen.RootFolders, error) {
	app.rootMu.RLock()
	defer app.rootMu.RUnlock()
	rows, err := movieRoots(app.store.Catalog).Order(ent.Asc(rootfolder.FieldPath)).All(ctx)
	result := gen.RootFolders{Roots: make([]gen.RootFolderResource, 0, len(rows))}
	for _, row := range rows {
		resource := rootResource(row)
		if err == nil {
			err = withScanSettings(ctx, app.store.Catalog, &resource)
		}
		result.Roots = append(result.Roots, resource)
	}
	return result, err
}

func (app *App) GetRootFolder(ctx context.Context, id string) (gen.RootFolderResource, error) {
	app.rootMu.RLock()
	defer app.rootMu.RUnlock()
	row, err := getMovieRoot(ctx, app.store.Catalog, id)
	if err != nil {
		return gen.RootFolderResource{}, err
	}
	resource := rootResource(row)
	return resource, withScanSettings(ctx, app.store.Catalog, &resource)
}

func (app *App) CreateRootFolder(ctx context.Context, input gen.RootFolderCreateInput) (gen.RootFolderResource, error) {
	// Runs after the unlock below: watchers follow the new settings now.
	defer app.refreshWatchers(context.WithoutCancel(ctx))
	app.rootMu.Lock()
	defer app.rootMu.Unlock()
	if string(input.Kind) != string(rootfolder.MediaKindMovie) {
		return gen.RootFolderResource{}, problem(http.StatusUnprocessableEntity, "root_kind_mismatch", "Only movie roots are supported.")
	}
	readOnly := input.ReadOnly != nil && *input.ReadOnly
	marker := uuid.New()
	var row *ent.RootFolder
	var rows []*ent.RootFolder
	var dir *os.Root
	created := false
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		var err error
		rows, err = tx.Catalog.RootFolder.Query().All(ctx)
		if err != nil {
			return err
		}
		if err := app.validateRootLocation(ctx, input.Path, rows, ""); err != nil {
			return err
		}
		dir, err = placement.OpenLibrary(input.Path)
		if err != nil {
			return invalidRootPath()
		}
		var defaultImport bool
		if !readOnly {
			_, err := defaultMovieRoot(ctx, tx.Catalog)
			if err != nil && !ent.IsNotFound(err) {
				return err
			}
			defaultImport = ent.IsNotFound(err)
		}
		scheme, err := rootSchemeID(ctx, tx.Catalog, namingscheme.KindMovie, input.DefaultNamingSchemeId, nil)
		if err != nil {
			return err
		}
		row, err = tx.Catalog.RootFolder.Create().SetID(marker.String()).SetPath(input.Path).
			SetMediaKind(rootfolder.MediaKindMovie).SetMarker(marker).SetReadOnly(readOnly).
			SetDefaultImport(defaultImport).SetNillableDefaultNamingSchemeID(scheme).Save(ctx)
		if err != nil {
			return err
		}
		if err := publishRootFolder(ctx, tx, row, "created"); err != nil {
			return err
		}
		if err := placement.CreateMarker(dir, marker); errors.Is(err, fs.ErrExist) {
			return problem(http.StatusConflict, "root_marker_exists", "The root already contains a marker.")
		} else if err != nil {
			return problem(http.StatusUnprocessableEntity, "validation_failed", "The root marker could not be created.")
		}
		created = true
		return nil
	})
	if dir != nil {
		defer dir.Close()
	}
	if err != nil {
		if created && placement.VerifyMarker(dir, marker) == nil {
			err = errors.Join(err, dir.Remove(placement.RootMarker))
		}
		return gen.RootFolderResource{}, err
	}
	app.setAdoptionRoots(append(rows, row))
	resource := rootResource(row)
	if err := withScanSettings(ctx, app.store.Catalog, &resource); err != nil {
		return gen.RootFolderResource{}, err
	}
	return resource, nil
}

func (app *App) ReplaceRootFolder(ctx context.Context, id, tag string, input gen.RootFolderUpdateInput) (gen.RootFolderResource, error) {
	// Runs after the unlock below: watchers follow the new settings now.
	defer app.refreshWatchers(context.WithoutCancel(ctx))
	app.rootMu.Lock()
	defer app.rootMu.Unlock()
	var updated *ent.RootFolder
	var rows []*ent.RootFolder
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := getMovieRoot(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := checkRootVersion(row, tag); err != nil {
			return err
		}
		rows, err = tx.Catalog.RootFolder.Query().All(ctx)
		if err != nil {
			return err
		}
		update := row.Update()
		if input.Path != nil && (*input.Path != row.Path || row.LegacyUnmarked) {
			if err := app.validateRootLocation(ctx, *input.Path, rows, id); err != nil {
				return err
			}
			destination, err := placement.OpenLibrary(*input.Path)
			if err != nil {
				return invalidRootPath()
			}
			defer destination.Close()
			if err := placement.VerifyMarker(destination, row.Marker); err != nil {
				return problem(http.StatusUnprocessableEntity, "validation_failed", "The new path must contain the root's existing marker.")
			}
			update.SetPath(*input.Path).SetLegacyUnmarked(false)
		}
		scheme, err := rootSchemeID(ctx, tx.Catalog, namingscheme.KindMovie, input.DefaultNamingSchemeId, row.DefaultNamingSchemeID)
		if err != nil {
			return err
		}
		if scheme == nil {
			update.ClearDefaultNamingSchemeID()
		} else {
			update.SetDefaultNamingSchemeID(*scheme)
		}
		if _, err := app.applyRootScanSettings(ctx, tx, id, input.Scan); err != nil {
			return err
		}
		updated, err = update.AddVersion(1).Save(ctx)
		if err != nil {
			return err
		}
		if err := publishRootFolder(ctx, tx, updated, "updated"); err != nil {
			return err
		}
		if row.DefaultImport && input.DefaultNamingSchemeId.IsSpecified() {
			scheme, err := movieRootScheme(ctx, tx.Catalog, updated)
			if err != nil {
				return err
			}
			return publishNaming(ctx, tx, gen.AssignmentUpdated, scheme)
		}
		return nil
	})
	if err != nil {
		return gen.RootFolderResource{}, err
	}
	for i, row := range rows {
		if row.ID == id {
			rows[i] = updated
			break
		}
	}
	app.setAdoptionRoots(rows)
	resource := rootResource(updated)
	if err := withScanSettings(ctx, app.store.Catalog, &resource); err != nil {
		return gen.RootFolderResource{}, err
	}
	return resource, nil
}

func (app *App) DeleteRootFolder(ctx context.Context, id, tag string) error {
	// Runs after the unlock below: watchers follow the new settings now.
	defer app.refreshWatchers(context.WithoutCancel(ctx))
	app.rootMu.Lock()
	defer app.rootMu.Unlock()
	var rows []*ent.RootFolder
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := getMovieRoot(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := checkRootVersion(row, tag); err != nil {
			return err
		}
		inUse, err := rootReferenced(ctx, tx, row)
		if err != nil {
			return err
		}
		if inUse {
			return problem(http.StatusConflict, "root_folder_in_use", "The root folder is referenced by the movie catalog or an import.")
		}
		if err := tx.Catalog.RootFolder.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
		rows, err = tx.Catalog.RootFolder.Query().All(ctx)
		if err != nil {
			return err
		}
		return publishRootFolder(ctx, tx, row, "deleted")
	})
	if err == nil {
		app.setAdoptionRoots(rows)
	}
	return err
}

func rootReferenced(ctx context.Context, tx *store.Tx, row *ent.RootFolder) (bool, error) {
	inUse, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(row.ID)).Exist(ctx)
	if inUse || err != nil {
		return inUse, err
	}
	// An import journal pins its root (downloads.root_folder_id is not a
	// foreign key).
	inUse, err = tx.Catalog.Download.Query().Where(download.RootFolderIDEQ(row.ID)).Exist(ctx)
	if inUse || err != nil {
		return inUse, err
	}
	// A library slot keeps its root even after its files are gone.
	inUse, err = tx.Catalog.TitleSlot.Query().Where(titleslot.RootFolderIDEQ(row.ID)).Exist(ctx)
	if inUse || err != nil || !row.DefaultImport {
		return inUse, err
	}
	// Monitored movie slots and their import journals resolve through the
	// default import root.
	if _, err := store.MonitoredMovie(ctx, tx.Catalog); err == nil || !ent.IsNotFound(err) {
		return err == nil, err
	}
	return tx.Catalog.Download.Query().Where(download.PhaseEQ(download.PhaseImporting), download.LibraryPathNEQ("")).Exist(ctx)
}

func checkRootVersion(row *ent.RootFolder, tag string) error {
	if tag != httpapi.NamingETag(row.Version) {
		return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not match the current root folder version.")
	}
	return nil
}

func rootSchemeID(ctx context.Context, catalog *ent.Client, kind namingscheme.Kind, requested nullable.Nullable[string], current *string) (*string, error) {
	switch {
	case !requested.IsSpecified():
		return current, nil
	case requested.IsNull():
		return nil, nil
	default:
		id, err := requested.Get()
		if err != nil {
			return nil, err
		}
		exists, err := catalog.NamingScheme.Query().Where(namingscheme.IDEQ(id), namingscheme.KindEQ(kind)).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if !exists {
			return nil, problem(http.StatusUnprocessableEntity, "validation_failed", "Select an existing stored "+string(kind)+" naming scheme or use null.")
		}
		return &id, nil
	}
}

func (app *App) validateRootLocation(ctx context.Context, path string, roots []*ent.RootFolder, exclude string) error {
	if !placement.CanonicalLibraryPath(path) {
		return invalidRootPath()
	}
	protected := []string{app.downloadDir, app.stateDir}
	for _, root := range roots {
		if root.ID != exclude {
			if placement.OverlappingRoots(path, root.Path) {
				return problem(http.StatusConflict, "conflict", "The path overlaps another root folder.")
			}
			protected = append(protected, root.Path)
		}
	}
	for _, other := range protected[:2] {
		if placement.OverlappingRoots(path, other) {
			return invalidRootPath()
		}
	}
	// Check directory identities as well as path spelling, including aliases
	// that expose a subtree under a different mount.
	if _, err := libraryadoption.Open(ctx, []string{path}, protected...); err != nil {
		if errors.Is(err, libraryadoption.ErrUnsupported) {
			return problem(http.StatusServiceUnavailable, "source_unavailable", "Root separation could not be verified on this platform.")
		}
		return invalidRootPath()
	}
	return nil
}

func invalidRootPath() error {
	return problem(http.StatusUnprocessableEntity, "validation_failed", "Choose an existing absolute library directory separated from other roots, state and downloads.")
}

func (app *App) setAdoptionRoots(rows []*ent.RootFolder) {
	protected := []string{app.stateDir, app.downloadDir}
	var registered []libraryadoption.RegisteredRoot
	for _, row := range rows {
		if row.ReadOnly && row.MediaKind == rootfolder.MediaKindMovie {
			registered = append(registered, libraryadoption.RegisteredRoot{
				ID: row.ID, Path: row.Path, Marker: row.Marker, LegacyUnmarked: row.LegacyUnmarked,
			})
		} else {
			protected = append(protected, row.Path)
		}
	}
	app.adoption = app.adoption.WithRegisteredRoots(registered, protected)
}

func inspectRoot(row *ent.RootFolder) (gen.RootFolderIssueReason, *int64) {
	dir, err := placement.OpenLibrary(row.Path)
	if err != nil {
		return "root_unavailable", nil
	}
	defer dir.Close()
	switch err := placement.VerifyMarker(dir, row.Marker); {
	case errors.Is(err, placement.ErrRootMarkerMissing):
		return "missing_marker", nil
	case errors.Is(err, placement.ErrRootMarkerMismatch):
		return "marker_mismatch", nil
	case err != nil:
		return "root_unavailable", nil
	case !row.ReadOnly && checkRootWritable(row.Path) != nil:
		return "root_not_writable", nil
	}
	free, _ := availableDirectoryBytes(dir)
	return "", free
}

func rootResource(row *ent.RootFolder) gen.RootFolderResource {
	body := gen.RootFolderResource{
		Id: row.ID, Path: row.Path, Kind: gen.RootFolderResourceKind(row.MediaKind), Marker: row.Marker,
		ReadOnly: row.ReadOnly, DefaultImport: row.DefaultImport, Version: row.Version,
		SlotDefinitionId: nullable.NewNullNullable[any](), DefaultNamingSchemeId: nullable.NewNullNullable[string](),
		Issues: []gen.RootFolderIssue{},
	}
	body.AddDefaults.AutoAdd = row.AutoAdd
	body.ImportOptions.Method = gen.RootFolderResourceImportOptionsMethod(row.ImportMethod)
	body.ImportOptions.VerifyHash = row.VerifyHash
	if row.DefaultNamingSchemeID != nil {
		body.DefaultNamingSchemeId.Set(*row.DefaultNamingSchemeID)
	}
	reason, free := inspectRoot(row)
	body.FreeBytes = free
	if reason != "" {
		body.Issues = append(body.Issues, gen.RootFolderIssue{Code: "platform.root_unavailable", Reason: reason})
	}
	return body
}

func publishRootFolder(ctx context.Context, tx *store.Tx, row *ent.RootFolder, action gen.RootFolderEventAction) error {
	return tx.Publish(ctx, "root_folders", "root_folder", gen.RootFolderEvent{
		Type: "root_folder", Id: row.ID, Kind: gen.RootFolderEventKind(row.MediaKind), Action: action, Version: row.Version,
	})
}
