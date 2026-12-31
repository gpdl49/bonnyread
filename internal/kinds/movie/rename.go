package movie

import (
	"context"
	"path"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
)

// RenameEntries renders each movie file with its root's scheme and returns
// the default scheme ID for the preview. An owner scopes an automatic plan.
func (n *Naming) RenameEntries(ctx context.Context, tx *store.Tx, plan *namingsvc.RenamePlan, owner *ent.Title) (string, error) {
	engine := n.parser()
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
	var files []catalogrow.MovieFile
	if owner == nil {
		files, err = catalogrow.MovieFiles(ctx, tx.Catalog)
	} else {
		files, err = catalogrow.MovieFilesOf(ctx, tx.Catalog, *owner.ItemID)
	}
	if err != nil || len(files) == 0 {
		return scheme.Id, err
	}
	var movies []*catalogrow.Movie
	if owner == nil {
		movies, err = catalogrow.AllMovies(ctx, tx.Catalog)
	} else {
		movies, err = catalogrow.Movies(ctx, tx.Catalog, item.IDEQ(*owner.ItemID))
	}
	if err != nil {
		return "", err
	}
	movieByID := make(map[int64]*catalogrow.Movie, len(movies))
	for _, movie := range movies {
		movieByID[movie.ID] = movie
	}
	query := namingsvc.ImportedNamingDownloads(tx.Catalog)
	if owner != nil {
		query.Where(download.HasTargetsWith(downloadtarget.ItemIDEQ(*owner.ItemID)))
	}
	downloads, err := query.WithTargets().All(ctx)
	if err != nil {
		return "", err
	}
	type fileKey struct {
		movieID int64
		path    string
	}
	journal := make(map[fileKey]*ent.Download, len(downloads))
	byDownload := make(map[string]*ent.Download, len(downloads))
	for _, row := range downloads {
		byDownload[row.ID] = row
		for _, target := range row.Edges.Targets {
			key := fileKey{target.ItemID, row.LibraryPath}
			if journal[key] == nil {
				journal[key] = row
			}
		}
	}
	schemes := map[string]namingsvc.NamingScheme{}
	readOnly := map[string]bool{}
	if library != nil {
		schemes[library.ID] = scheme
		readOnly[library.ID] = library.ReadOnly
	}
	for _, file := range files {
		rootID := file.RootFolderID
		effective, ok := schemes[rootID]
		if !ok {
			root, err := tx.Catalog.RootFolder.Get(ctx, rootID)
			if err != nil {
				return "", err
			}
			effective, err = namingsvc.MovieRootScheme(ctx, tx.Catalog, root)
			if err != nil {
				return "", err
			}
			schemes[rootID] = effective
			readOnly[rootID] = root.ReadOnly
		}
		if owner != nil && (!effective.Options.Rename || readOnly[rootID]) {
			continue
		}
		invalidScheme := namingsvc.HasNamingErrors(namingsvc.NamingIssues(namingscheme.KindMovie, effective.Templates, effective.Options))
		schemeID := effective.Id
		entry := namingsvc.RenamePlanEntry{MediaFileId: int(file.ID), MovieId: int(file.ItemID), CurrentPath: filepath.ToSlash(file.Path),
			Kind: namingsvc.RenamePlanEntryMovie, RootId: rootID, SchemeId: &schemeID}
		movie := movieByID[file.ItemID]
		switch {
		case file.Source != nil && *file.Source == catalogfile.SourceLibraryImport || owner == nil && movie != nil && !movie.Monitored:
			namingsvc.BlockRename(&entry, namingsvc.AdoptedReadOnly)
		case file.State == catalogfile.StateMissing:
			namingsvc.BlockRename(&entry, namingsvc.Missing)
		case invalidScheme || movie == nil:
			namingsvc.BlockRename(&entry, namingsvc.InvalidScheme)
		default:
			name, release := filepath.Base(file.Path), ""
			row := journal[fileKey{file.ItemID, file.Path}]
			if file.DownloadID != nil && byDownload[*file.DownloadID] != nil {
				row = byDownload[*file.DownloadID]
			}
			if row != nil {
				name, release = namingsvc.NamingDownloadInputs(row)
			}
			movieNaming := NamingMovie(engine, movie, release)
			movieNaming.MediaInfo = naming.FileMediaInfo(ctx, tx.Catalog, file.CatalogFile)
			proposed, _ := namingsvc.RenderMovieScheme(effective, movieNaming, name)
			namingsvc.SetProposed(&entry, proposed)
			if owner != nil && entry.Status == namingsvc.Rename {
				from, to := path.Dir(entry.CurrentPath), path.Dir(proposed)
				if from != "." && from != to && movie.Folder == from && movie.RootID == rootID {
					entry.Folder = &namingsvc.RenameFolder{SlotID: movie.TitleSlotID, From: from, To: to}
				}
			}
		}
		plan.Entries = append(plan.Entries, entry)
	}
	return scheme.Id, nil
}
