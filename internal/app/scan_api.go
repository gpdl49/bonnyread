package app

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

var (
	_ httpapi.ScanBackend = (*App)(nil)
)

// scanRootTarget is the scope target of a scanned root: the movie or TV
// kind and the root's library groups.
func scanRootTarget(ctx context.Context, client *ent.Client, root *ent.RootFolder) (access.Target, error) {
	target, err := rootTarget(ctx, client, root.ID)
	if root.MediaKind == rootfolder.MediaKindTv {
		target.Kind = access.KindTV
	}
	return target, err
}

// scanEventVisible shows library events only to callers whose library:read
// scope covers the event's root (IAM-064).
func (app *App) scanEventVisible(ctx context.Context, principal access.Principal, event httpapi.Event) (bool, error) {
	scope := access.ScopeFilter(principal, "library:read")
	allMovies, _ := scope.LibraryGroups(access.KindMovie)
	allTV, _ := scope.LibraryGroups(access.KindTV)
	if allMovies && allTV {
		return true, nil
	}
	var body struct {
		RootID string `json:"rootId"`
	}
	if err := json.Unmarshal(event.Data, &body); err != nil || body.RootID == "" {
		return false, nil
	}
	root, err := app.store.Catalog.RootFolder.Get(ctx, body.RootID)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	target, err := scanRootTarget(ctx, app.store.Catalog, root)
	if err != nil {
		return false, err
	}
	if all, _ := scope.LibraryGroups(target.Kind); all {
		return true, nil
	}
	return scope.Contains(target), nil
}

// R8b owns the movie-specific missing file projection.
func (app *App) missingMovieFiles(ctx context.Context, roots []string) ([]scanning.MissingFile, error) {
	files, err := catalogrow.MovieFiles(ctx, app.store.Catalog, catalogfile.RootFolderIDIn(roots...), catalogfile.StateEQ(catalogfile.StateMissing))
	if err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(a, b catalogrow.MovieFile) int {
		if c := a.MissingSince.Compare(*b.MissingSince); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	ids := make([]int64, 0, len(files))
	for _, file := range files {
		ids = append(ids, file.ItemID)
	}
	movies, err := catalogrow.Movies(ctx, app.store.Catalog, item.IDIn(ids...))
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*catalogrow.Movie, len(movies))
	for _, m := range movies {
		byID[m.ID] = m
	}
	result := make([]scanning.MissingFile, 0, len(files))
	movie := string(rootfolder.MediaKindMovie)
	for _, file := range files {
		since := file.MissingSince.UTC()
		item := scanning.MissingFile{Id: strconv.FormatInt(file.ID, 10), RootId: file.RootFolderID, Path: file.Path, ItemId: strconv.FormatInt(file.ItemID, 10),
			SizeBytes: file.SizeBytes, MissingSince: since, DeleteAfter: since.Add(scanGrace), MediaKind: &movie}
		if m := byID[file.ItemID]; m != nil {
			item.Title, item.Year = m.Title, m.Year
		}
		result = append(result, item)
	}
	return result, nil
}

func (app *App) scanRootVisibility(ctx context.Context) scanning.RootVisibility {
	scope := access.ScopeFilter(requestPrincipal(ctx), "library:read")
	return func(ctx context.Context, root *ent.RootFolder) (bool, error) {
		target, err := scanRootTarget(ctx, app.store.Catalog, root)
		if err != nil {
			return false, err
		}
		all, _ := scope.LibraryGroups(target.Kind)
		return all || scope.Contains(target), nil
	}
}

func (app *App) ScanRootFolder(ctx context.Context, rootID string, mode gen.LibraryScanRequestMode) (gen.LibraryScanAccepted, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	result, err := app.scanService().ScanRootFolder(ctx, rootID, string(mode), func(ctx context.Context, root *ent.RootFolder) error {
		target, err := scanRootTarget(ctx, app.store.Catalog, root)
		if err != nil {
			return err
		}
		if err := authorizeTarget(ctx, "library:execute:import", target); err != nil {
			return app.recordScopeDenied(ctx, err)
		}
		return nil
	})
	if errors.Is(err, scanning.ErrRootNotFound) {
		err = problem(404, "not_found", err.Error())
	}
	return httpapi.ScanAcceptedToWire(result), err
}

func (app *App) ListLibraryScans(ctx context.Context) (gen.LibraryScanList, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	values, err := app.scanService().ListLibraryScans(ctx, app.scanRootVisibility(ctx))
	return httpapi.ScanListToWire(values), err
}

func (app *App) ListMissingFiles(ctx context.Context, rootID string) (gen.MissingFileList, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	values, err := app.scanService().ListMissingFiles(ctx, rootID, app.scanRootVisibility(ctx), app.missingMovieFiles, app.missingTVFiles)
	return httpapi.MissingFilesToWire(values), err
}

func (app *App) ListUnmappedFiles(ctx context.Context, rootID string) (gen.UnmappedFileList, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	values, err := app.scanService().ListUnmappedFiles(ctx, rootID, app.scanRootVisibility(ctx))
	return httpapi.UnmappedFilesToWire(values), err
}
