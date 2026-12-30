package movie

import (
	"context"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
)

// RenameEntries adds the movie files, rendered with the default movie
// root's scheme, and returns that scheme's id.
func RenameEntries(ctx context.Context, engine releaseparser.Engine, tx *store.Tx, plan *namingsvc.RenamePlan) (string, error) {
	library, err := libraryroots.DefaultMovieRoot(ctx, tx.Catalog)
	if err != nil && !ent.IsNotFound(err) {
		return "", err
	}
	scheme := namingsvc.BuiltinMovieScheme()
	if library != nil {
		if scheme, err = namingsvc.MovieRootScheme(ctx, tx.Catalog, library); err != nil {
			return "", err
		}
	}
	files, err := catalogrow.MovieFiles(ctx, tx.Catalog)
	if err != nil || len(files) == 0 {
		return scheme.Id, err
	}
	movies, err := catalogrow.AllMovies(ctx, tx.Catalog)
	if err != nil {
		return "", err
	}
	movieByID := make(map[int64]*catalogrow.Movie, len(movies))
	for _, movie := range movies {
		movieByID[movie.ID] = movie
	}
	downloads, err := namingsvc.ImportedNamingDownloads(tx.Catalog).WithTargets().All(ctx)
	if err != nil {
		return "", err
	}
	type fileKey struct {
		movieID int64
		path    string
	}
	journal := make(map[fileKey]*ent.Download, len(downloads))
	for _, row := range downloads {
		for _, target := range row.Edges.Targets {
			key := fileKey{target.ItemID, row.LibraryPath}
			if journal[key] == nil {
				journal[key] = row
			}
		}
	}
	invalidScheme := namingsvc.HasNamingErrors(namingsvc.NamingIssues(namingscheme.KindMovie, scheme.Templates, scheme.Options))
	kind, schemeID := namingsvc.RenamePlanEntryMovie, scheme.Id
	for _, file := range files {
		rootID := file.RootFolderID
		entry := namingsvc.RenamePlanEntry{MediaFileId: int(file.ID), MovieId: int(file.ItemID), CurrentPath: filepath.ToSlash(file.Path),
			Kind: kind, RootId: rootID, SchemeId: &schemeID}
		movie := movieByID[file.ItemID]
		switch {
		case file.Source != nil && *file.Source == catalogfile.SourceLibraryImport || movie != nil && !movie.Monitored:
			namingsvc.BlockRename(&entry, namingsvc.AdoptedReadOnly)
		case file.State == catalogfile.StateMissing:
			namingsvc.BlockRename(&entry, namingsvc.Missing)
		case invalidScheme || movie == nil || library == nil:
			namingsvc.BlockRename(&entry, namingsvc.InvalidScheme)
		default:
			name, release := filepath.Base(file.Path), ""
			if row := journal[fileKey{file.ItemID, file.Path}]; row != nil {
				name, release = namingsvc.NamingDownloadInputs(row)
			}
			movieNaming := NamingMovie(engine, movie, release)
			movieNaming.MediaInfo = naming.FileMediaInfo(ctx, tx.Catalog, file.CatalogFile)
			proposed, _ := namingsvc.RenderMovieScheme(scheme, movieNaming, name)
			namingsvc.SetProposed(&entry, proposed)
		}
		plan.Entries = append(plan.Entries, entry)
	}
	return scheme.Id, nil
}
