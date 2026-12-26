package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/placement"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/store/ent/namingscheme"
)

type renamePlanEntry = struct {
	CurrentPath  string                       `json:"currentPath"`
	MediaFileId  int                          `json:"mediaFileId"`
	MovieId      int                          `json:"movieId"`
	ProposedPath string                       `json:"proposedPath"`
	Reason       *gen.RenamePlanEntriesReason `json:"reason,omitempty"`
	Status       gen.RenamePlanEntriesStatus  `json:"status"`
}

func (app *App) GetRenamePlan(ctx context.Context) (gen.RenamePlan, error) {
	app.rootMu.RLock()
	defer app.rootMu.RUnlock()
	var library *ent.RootFolder
	plan := gen.RenamePlan{Entries: []renamePlanEntry{}}
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		libraryRow, err := defaultMovieRoot(ctx, tx.Catalog)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		library = libraryRow
		scheme := builtinMovieScheme()
		if library != nil {
			scheme, err = movieRootScheme(ctx, tx.Catalog, library)
			if err != nil {
				return err
			}
		}
		plan.SchemeId = scheme.Id
		files, err := store.MovieFiles(ctx, tx.Catalog)
		if err != nil || len(files) == 0 {
			return err
		}
		movies, err := store.AllMovies(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		movieByID := make(map[int64]*store.Movie, len(movies))
		for _, movie := range movies {
			movieByID[movie.ID] = movie
		}
		downloads, err := importedNamingDownloads(tx.Catalog).WithTargets().All(ctx)
		if err != nil {
			return err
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
		invalidScheme := hasNamingErrors(namingIssues(namingscheme.KindMovie, scheme.Templates, scheme.Options))
		for _, file := range files {
			entry := renamePlanEntry{MediaFileId: int(file.ID), MovieId: int(file.ItemID), CurrentPath: filepath.ToSlash(file.Path)}
			movie := movieByID[file.ItemID]
			switch {
			case valueOf(file.Source) == catalogfile.SourceLibraryImport || movie != nil && !movie.Monitored:
				blockRename(&entry, gen.AdoptedReadOnly)
			case invalidScheme || movie == nil || library == nil:
				blockRename(&entry, gen.InvalidScheme)
			default:
				name, release := filepath.Base(file.Path), ""
				if row := journal[fileKey{file.ItemID, file.Path}]; row != nil {
					name, release = namingDownloadInputs(row)
				}
				entry.ProposedPath, _ = renderMovieScheme(scheme, namingMovie(movie, release), name)
				switch entry.ProposedPath {
				case "":
					blockRename(&entry, gen.EmptyPath)
				case entry.CurrentPath:
					entry.Status = gen.Unchanged
				default:
					entry.Status = gen.Rename
				}
			}
			plan.Entries = append(plan.Entries, entry)
		}
		return nil
	})
	if err != nil {
		return gen.RenamePlan{}, err
	}

	var root *os.Root
	defer func() {
		if root != nil {
			_ = root.Close()
		}
	}()
	directories := make(map[string][]fs.DirEntry)
	for index := range plan.Entries {
		entry := &plan.Entries[index]
		if entry.Status != gen.Rename {
			continue
		}
		if renameCatalogCollision(*entry, plan.Entries) {
			blockRename(entry, gen.Collision)
			continue
		}
		if root == nil {
			root, err = placement.OpenLibrary(library.Path)
			if err != nil || placement.VerifyMarker(root, library.Marker) != nil {
				return gen.RenamePlan{}, problem(503, "source_unavailable", "The movie import root is unavailable.")
			}
		}
		collision, err := renameDiskCollision(ctx, root.FS(), directories, *entry)
		if err != nil {
			return gen.RenamePlan{}, err
		}
		if collision {
			blockRename(entry, gen.Collision)
		}
	}
	// Collisions are judged against every file; the caller then sees only
	// entries for movies in its library:read scope (IAM-064).
	all, inScope, err := moviesInScope(ctx, app.store.Catalog, "library:read")
	if err != nil {
		return gen.RenamePlan{}, err
	}
	if !all {
		plan.Entries = slices.DeleteFunc(plan.Entries, func(entry renamePlanEntry) bool { return !inScope[int64(entry.MovieId)] })
	}
	return plan, nil
}

func importedNamingDownloads(catalog *ent.Client) *ent.DownloadQuery {
	return catalog.Download.Query().Where(download.PhaseEQ(download.PhaseImported), download.LibraryPathNEQ(""), download.SourcePathNEQ(""), store.NotTVDownload()).
		Order(ent.Desc(download.FieldID))
}

func namingDownloadInputs(row *ent.Download) (string, string) {
	return filepath.Base(row.SourcePath), row.ReleaseTitle
}

func blockRename(entry *renamePlanEntry, reason gen.RenamePlanEntriesReason) {
	entry.Status, entry.Reason = gen.Blocked, &reason
}

func renameCatalogCollision(entry renamePlanEntry, entries []renamePlanEntry) bool {
	for _, other := range entries {
		if entry.MediaFileId == other.MediaFileId || other.Reason != nil && *other.Reason == gen.AdoptedReadOnly {
			continue
		}
		if conflictingNamingPaths(entry.ProposedPath, other.CurrentPath) ||
			other.ProposedPath != "" && conflictingNamingPaths(entry.ProposedPath, other.ProposedPath) {
			return true
		}
	}
	return false
}

func conflictingNamingPaths(left, right string) bool {
	// A file and directory cannot share the same key. Check ancestors too:
	// two desired paths cannot create differently spelled aliases of a folder.
	a, b := strings.Split(left, "/"), strings.Split(right, "/")
	for index := range min(len(a), len(b)) {
		if placement.LibraryPathKey(a[index]) != placement.LibraryPathKey(b[index]) {
			return false
		}
		if a[index] != b[index] {
			return true
		}
	}
	return true
}

func renameDiskCollision(ctx context.Context, tree fs.FS, directories map[string][]fs.DirEntry, entry renamePlanEntry) (bool, error) {
	parts := strings.Split(entry.ProposedPath, "/")
	parent := "."
	for index, part := range parts {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		entries, cached := directories[parent]
		if !cached {
			var err error
			entries, err = fs.ReadDir(tree, parent)
			if errors.Is(err, fs.ErrNotExist) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			directories[parent] = entries
		}
		key := placement.LibraryPathKey(part)
		found := false
		for _, existing := range entries {
			if placement.LibraryPathKey(existing.Name()) != key {
				continue
			}
			if index == len(parts)-1 {
				if !existing.Type().IsRegular() || filepath.ToSlash(filepath.Join(parent, existing.Name())) != entry.CurrentPath {
					return true, nil
				}
			} else if existing.Name() != part || !existing.IsDir() {
				return true, nil
			}
			found = true
		}
		if !found {
			return false, nil
		}
		parent = filepath.Join(parent, part)
	}
	return false, nil
}
