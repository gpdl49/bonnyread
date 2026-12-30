package roots

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

func movieRoots(catalog *ent.Client) *ent.RootFolderQuery {
	return catalog.RootFolder.Query().Where(rootfolder.MediaKindEQ(rootfolder.MediaKindMovie))
}

func DefaultMovieRoot(ctx context.Context, catalog *ent.Client) (*ent.RootFolder, error) {
	return movieRoots(catalog).Where(rootfolder.DefaultImportEQ(true)).Only(ctx)
}

func getMovieRoot(ctx context.Context, catalog *ent.Client, id string) (*ent.RootFolder, error) {
	row, err := movieRoots(catalog).Where(rootfolder.IDEQ(id)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, problem(http.StatusNotFound, "not_found", "Movie root folder not found.")
	}
	return row, err
}

func (service *Service) ListRootFolders(ctx context.Context) ([]View, error) {
	service.state.RLock()
	defer service.state.RUnlock()
	rows, err := movieRoots(service.store.Catalog).Order(ent.Asc(rootfolder.FieldPath)).All(ctx)
	result := make([]View, 0, len(rows))
	for _, row := range rows {
		resource := service.rootResource(row)
		if err == nil {
			err = withScanSettings(ctx, service.store.Catalog, &resource)
		}
		result = append(result, resource)
	}
	return result, err
}

func (service *Service) GetRootFolder(ctx context.Context, id string) (View, error) {
	service.state.RLock()
	defer service.state.RUnlock()
	row, err := getMovieRoot(ctx, service.store.Catalog, id)
	if err != nil {
		return View{}, err
	}
	resource := service.rootResource(row)
	return resource, withScanSettings(ctx, service.store.Catalog, &resource)
}

func (service *Service) CreateRootFolder(ctx context.Context, input CreateInput) (View, error) {
	// Runs after the unlock below: watchers follow the new settings now.
	defer service.refreshWatchers(context.WithoutCancel(ctx))
	service.state.Lock()
	defer service.state.Unlock()
	if string(input.Kind) != string(rootfolder.MediaKindMovie) {
		return View{}, problem(http.StatusUnprocessableEntity, "root_kind_mismatch", "Only movie roots are supported.")
	}
	readOnly := input.ReadOnly != nil && *input.ReadOnly
	marker := uuid.New()
	var row *ent.RootFolder
	var rows []*ent.RootFolder
	var dir *os.Root
	created := false
	err := service.store.Transact(ctx, func(tx *store.Tx) error {
		var err error
		rows, err = tx.Catalog.RootFolder.Query().All(ctx)
		if err != nil {
			return err
		}
		if err := service.ValidateRootLocation(ctx, input.Path, rows, ""); err != nil {
			return err
		}
		dir, err = placement.OpenLibrary(input.Path)
		if err != nil {
			return InvalidRootPath()
		}
		var defaultImport bool
		if !readOnly {
			_, err := DefaultMovieRoot(ctx, tx.Catalog)
			if err != nil && !ent.IsNotFound(err) {
				return err
			}
			defaultImport = ent.IsNotFound(err)
		}
		scheme, err := RootSchemeID(ctx, tx.Catalog, namingscheme.KindMovie, input.DefaultNamingSchemeID, nil)
		if err != nil {
			return err
		}
		row, err = tx.Catalog.RootFolder.Create().SetID(marker.String()).SetPath(input.Path).
			SetMediaKind(rootfolder.MediaKindMovie).SetMarker(marker).SetReadOnly(readOnly).
			SetDefaultImport(defaultImport).SetNillableDefaultNamingSchemeID(scheme).Save(ctx)
		if err != nil {
			return err
		}
		if err := PublishRootFolder(ctx, tx, row, "created"); err != nil {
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
		return View{}, err
	}
	service.setAdoptionRoots(append(rows, row))
	resource := service.rootResource(row)
	if err := withScanSettings(ctx, service.store.Catalog, &resource); err != nil {
		return View{}, err
	}
	return resource, nil
}

func (service *Service) ReplaceRootFolder(ctx context.Context, id, tag string, input UpdateInput) (View, error) {
	// Runs after the unlock below: watchers follow the new settings now.
	defer service.refreshWatchers(context.WithoutCancel(ctx))
	service.state.Lock()
	defer service.state.Unlock()
	var updated *ent.RootFolder
	var rows []*ent.RootFolder
	err := service.store.Transact(ctx, func(tx *store.Tx) error {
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
			if err := service.ValidateRootLocation(ctx, *input.Path, rows, id); err != nil {
				return err
			}
			destination, err := placement.OpenLibrary(*input.Path)
			if err != nil {
				return InvalidRootPath()
			}
			defer destination.Close()
			if err := placement.VerifyMarker(destination, row.Marker); err != nil {
				return problem(http.StatusUnprocessableEntity, "validation_failed", "The new path must contain the root's existing marker.")
			}
			update.SetPath(*input.Path).SetLegacyUnmarked(false)
		}
		scheme, err := RootSchemeID(ctx, tx.Catalog, namingscheme.KindMovie, input.DefaultNamingSchemeID, row.DefaultNamingSchemeID)
		if err != nil {
			return err
		}
		if scheme == nil {
			update.ClearDefaultNamingSchemeID()
		} else {
			update.SetDefaultNamingSchemeID(*scheme)
		}
		if _, err := applyRootScanSettings(ctx, tx, id, input.Scan); err != nil {
			return err
		}
		updated, err = update.AddVersion(1).Save(ctx)
		if err != nil {
			return err
		}
		if err := PublishRootFolder(ctx, tx, updated, "updated"); err != nil {
			return err
		}
		if row.DefaultImport && input.DefaultNamingSchemeID.IsSpecified() {
			return service.namingChanged(ctx, tx, updated)
		}
		return nil
	})
	if err != nil {
		return View{}, err
	}
	for i, row := range rows {
		if row.ID == id {
			rows[i] = updated
			break
		}
	}
	service.setAdoptionRoots(rows)
	resource := service.rootResource(updated)
	if err := withScanSettings(ctx, service.store.Catalog, &resource); err != nil {
		return View{}, err
	}
	return resource, nil
}

func (service *Service) DeleteRootFolder(ctx context.Context, id, tag string) error {
	// Runs after the unlock below: watchers follow the new settings now.
	defer service.refreshWatchers(context.WithoutCancel(ctx))
	service.state.Lock()
	defer service.state.Unlock()
	var rows []*ent.RootFolder
	err := service.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := getMovieRoot(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := checkRootVersion(row, tag); err != nil {
			return err
		}
		inUse, err := RootReferenced(ctx, tx, row)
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
		return PublishRootFolder(ctx, tx, row, "deleted")
	})
	if err == nil {
		service.setAdoptionRoots(rows)
	}
	return err
}

func RootReferenced(ctx context.Context, tx *store.Tx, row *ent.RootFolder) (bool, error) {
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
	if _, err := catalogrow.MonitoredMovie(ctx, tx.Catalog); err == nil || !ent.IsNotFound(err) {
		return err == nil, err
	}
	return tx.Catalog.Download.Query().Where(download.PhaseEQ(download.PhaseImporting), download.LibraryPathNEQ("")).Exist(ctx)
}

func checkRootVersion(row *ent.RootFolder, tag string) error {
	if tag != strconv.Quote(strconv.Itoa(row.Version)) {
		return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not match the current root folder version.")
	}
	return nil
}

func RootSchemeID(ctx context.Context, catalog *ent.Client, kind namingscheme.Kind, requested nullable.Nullable[string], current *string) (*string, error) {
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

func (service *Service) ValidateRootLocation(ctx context.Context, path string, roots []*ent.RootFolder, exclude string) error {
	if !placement.CanonicalLibraryPath(path) {
		return InvalidRootPath()
	}
	protected := []string{service.downloadDir, service.stateDir}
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
			return InvalidRootPath()
		}
	}
	// Check directory identities as well as path spelling, including aliases
	// that expose a subtree under a different mount.
	if _, err := libraryadoption.Open(ctx, []string{path}, protected...); err != nil {
		if errors.Is(err, libraryadoption.ErrUnsupported) {
			return problem(http.StatusServiceUnavailable, "source_unavailable", "Root separation could not be verified on this platform.")
		}
		return InvalidRootPath()
	}
	return nil
}

func InvalidRootPath() error {
	return problem(http.StatusUnprocessableEntity, "validation_failed", "Choose an existing absolute library directory separated from other roots, state and downloads.")
}

func (service *Service) setAdoptionRoots(rows []*ent.RootFolder) {
	protected := []string{service.stateDir, service.downloadDir}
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
	service.state.adoption = service.state.adoption.WithRegisteredRoots(registered, protected)
}

func InspectRoot(row *ent.RootFolder, availableDirectoryBytes func(*os.Root) (*int64, error)) (string, *int64) {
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
	case !row.ReadOnly && placement.DirectoryWritable(row.Path) != nil:
		return "root_not_writable", nil
	}
	if availableDirectoryBytes == nil {
		return "", nil
	}
	free, _ := availableDirectoryBytes(dir)
	return "", free
}

type View struct {
	*ent.RootFolder
	FreeBytes *int64
	Issue     string
	Scan      ScanSettings
}

func (service *Service) rootResource(row *ent.RootFolder) View {
	reason, free := InspectRoot(row, service.availableBytes)
	return View{RootFolder: row, FreeBytes: free, Issue: reason}
}

func PublishRootFolder(ctx context.Context, tx *store.Tx, row *ent.RootFolder, action string) error {
	return tx.Publish(ctx, "root_folders", "root_folder", rootEvent{
		Type: "root_folder", ID: row.ID, Kind: row.MediaKind, Action: action, Version: row.Version,
	})
}

// TVMonitoringRootID is the legacy TV root ID.
const TVMonitoringRootID = "tv-library"

// overlapsLibrary refuses data removal when a save path overlaps any library
// root, so a client removal can never reach library files.
func OverlapsLibrary(ctx context.Context, catalog *ent.Client, savePath string) bool {
	roots, err := catalog.RootFolder.Query().All(ctx)
	if err != nil {
		return true
	}
	for _, root := range roots {
		if placement.OverlappingRoots(root.Path, savePath) {
			return true
		}
	}
	return false
}

// libraryShares reports whether the movie's library file shares storage
// with this Download's payload. It compares the one recorded source and
// destination pair; it is not a link-count scan. A library file the catalog
// records but that cannot be inspected counts as shared.
func LibraryShares(ctx context.Context, db *store.Store, downloadDir string, row *ent.Download) (bool, error) {
	if row.SourcePath == "" || row.LibraryPath == "" {
		return false, nil
	}
	// A TV import journal pins its root; a movie uses the default root.
	var root *ent.RootFolder
	var err error
	if row.RootFolderID != nil {
		root, err = db.Catalog.RootFolder.Get(ctx, *row.RootFolderID)
	} else {
		root, err = DefaultMovieRoot(ctx, db.Catalog)
	}
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	recorded, err := db.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(root.ID), catalogfile.PathEQ(row.LibraryPath)).Exist(ctx)
	if err != nil {
		return false, err
	}
	source, sourceErr := os.Stat(filepath.Join(downloadDir, row.SourcePath))
	if errors.Is(sourceErr, os.ErrNotExist) {
		return false, nil
	}
	library, libraryErr := os.Stat(filepath.Join(root.Path, row.LibraryPath))
	if sourceErr != nil || libraryErr != nil {
		return recorded && !errors.Is(libraryErr, os.ErrNotExist), nil
	}
	return os.SameFile(source, library), nil
}
