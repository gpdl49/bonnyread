package app

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

type renamePlanEntry = gen.RenamePlanEntry

// GetRenamePlan renders the effective scheme for every movie and TV episode
// file and diffs it against the current path (IMP-068). It never writes.
func (app *App) GetRenamePlan(ctx context.Context) (gen.RenamePlan, error) {
	app.rootMu.RLock()
	defer app.rootMu.RUnlock()
	plan, err := app.renamePlan(ctx)
	if err != nil {
		return gen.RenamePlan{}, err
	}
	// Collisions are judged against every file; the caller then sees only
	// entries in its library:read scope (IAM-064).
	visible, err := renameScope(ctx, app.store.Catalog)
	if err != nil {
		return gen.RenamePlan{}, err
	}
	plan.Entries = slices.DeleteFunc(plan.Entries, func(entry renamePlanEntry) bool { return !visible(entry) })
	return plan, nil
}

// renamePlan computes the whole plan, unscoped. The caller holds rootMu.
func (app *App) renamePlan(ctx context.Context) (gen.RenamePlan, error) {
	roots := make(map[string]*ent.RootFolder)
	plan := gen.RenamePlan{Entries: []renamePlanEntry{}}
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		rows, err := tx.Catalog.RootFolder.Query().All(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			roots[row.ID] = row
		}
		if plan.SchemeId, err = movieRenameEntries(ctx, app.releaseParser, tx, &plan); err != nil {
			return err
		}
		return tvRenameEntries(ctx, tx, &plan)
	})
	if err != nil {
		return gen.RenamePlan{}, err
	}
	slices.SortStableFunc(plan.Entries, func(a, b renamePlanEntry) int {
		return cmp.Or(strings.Compare(a.CurrentPath, b.CurrentPath), cmp.Compare(a.MediaFileId, b.MediaFileId))
	})

	opened := make(map[string]*os.Root)
	defer func() {
		for _, root := range opened {
			_ = root.Close()
		}
	}()
	directories := make(map[string]map[string][]fs.DirEntry)
	for index := range plan.Entries {
		entry := &plan.Entries[index]
		if entry.Status != gen.Rename {
			continue
		}
		if renameCatalogCollision(*entry, plan.Entries) {
			blockRename(entry, gen.Collision)
			continue
		}
		rootID := entry.RootId
		root, ok := opened[rootID]
		if !ok {
			row := roots[rootID]
			if row == nil {
				return gen.RenamePlan{}, problem(503, "source_unavailable", "A library root is unavailable.")
			}
			root, err = placement.OpenLibrary(row.Path)
			if err != nil || placement.VerifyMarker(root, row.Marker) != nil {
				if root != nil {
					_ = root.Close()
				}
				return gen.RenamePlan{}, problem(503, "source_unavailable", "The library root "+rootID+" is unavailable.")
			}
			opened[rootID] = root
			directories[rootID] = make(map[string][]fs.DirEntry)
		}
		collision, err := renameDiskCollision(ctx, root.FS(), directories[rootID], *entry)
		if err != nil {
			return gen.RenamePlan{}, err
		}
		if collision {
			blockRename(entry, gen.Collision)
		}
	}
	return plan, nil
}

// movieRenameEntries adds the movie files, rendered with the default movie
// root's scheme, and returns that scheme's id.
func movieRenameEntries(ctx context.Context, engine releaseparser.Engine, tx *store.Tx, plan *gen.RenamePlan) (string, error) {
	library, err := libraryroots.DefaultMovieRoot(ctx, tx.Catalog)
	if err != nil && !ent.IsNotFound(err) {
		return "", err
	}
	scheme := builtinMovieScheme()
	if library != nil {
		if scheme, err = movieRootScheme(ctx, tx.Catalog, library); err != nil {
			return "", err
		}
	}
	files, err := store.MovieFiles(ctx, tx.Catalog)
	if err != nil || len(files) == 0 {
		return scheme.Id, err
	}
	movies, err := store.AllMovies(ctx, tx.Catalog)
	if err != nil {
		return "", err
	}
	movieByID := make(map[int64]*store.Movie, len(movies))
	for _, movie := range movies {
		movieByID[movie.ID] = movie
	}
	downloads, err := importedNamingDownloads(tx.Catalog).WithTargets().All(ctx)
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
	invalidScheme := hasNamingErrors(namingIssues(namingscheme.KindMovie, scheme.Templates, scheme.Options))
	kind, schemeID := gen.RenamePlanEntryMovie, scheme.Id
	for _, file := range files {
		rootID := file.RootFolderID
		entry := renamePlanEntry{MediaFileId: int(file.ID), MovieId: int(file.ItemID), CurrentPath: filepath.ToSlash(file.Path),
			Kind: kind, RootId: rootID, SchemeId: &schemeID}
		movie := movieByID[file.ItemID]
		switch {
		case valueOf(file.Source) == catalogfile.SourceLibraryImport || movie != nil && !movie.Monitored:
			blockRename(&entry, gen.AdoptedReadOnly)
		case file.State == catalogfile.StateMissing:
			blockRename(&entry, gen.Missing)
		case invalidScheme || movie == nil || library == nil:
			blockRename(&entry, gen.InvalidScheme)
		default:
			name, release := filepath.Base(file.Path), ""
			if row := journal[fileKey{file.ItemID, file.Path}]; row != nil {
				name, release = namingDownloadInputs(row)
			}
			movieNaming := namingMovie(engine, movie, release)
			movieNaming.MediaInfo = fileMediaInfo(ctx, tx.Catalog, file.CatalogFile)
			proposed, _ := renderMovieScheme(scheme, movieNaming, name)
			setProposed(&entry, proposed)
		}
		plan.Entries = append(plan.Entries, entry)
	}
	return scheme.Id, nil
}

// tvRenameEntries adds the TV episode files, each rendered below its
// TitleSlot's series folder with the slot's resolved scheme (DOM-044).
func tvRenameEntries(ctx context.Context, tx *store.Tx, plan *gen.RenamePlan) error {
	files, err := store.TVFiles(ctx, tx.Catalog)
	if err != nil || len(files) == 0 {
		return err
	}
	var slotIDs, episodeIDs []int64
	for _, file := range files {
		slotIDs = append(slotIDs, file.TitleSlotID)
		episodeIDs = append(episodeIDs, file.EpisodeIDs...)
	}
	slots, err := tx.Catalog.TitleSlot.Query().Where(titleslot.IDIn(slotIDs...)).
		WithTitle().WithRootFolder().WithSlotDefinition().All(ctx)
	if err != nil {
		return err
	}
	slotByID := make(map[int64]*ent.TitleSlot, len(slots))
	var seriesIDs []int64
	for _, slot := range slots {
		slotByID[slot.ID] = slot
		if id := slot.Edges.Title.EntityID; id != nil {
			seriesIDs = append(seriesIDs, *id)
		}
	}
	series, err := tx.Catalog.Entity.Query().Where(entity.IDIn(seriesIDs...)).All(ctx)
	if err != nil {
		return err
	}
	seriesByID := make(map[int64]*ent.Entity, len(series))
	for _, row := range series {
		seriesByID[row.ID] = row
	}
	episodes, err := tx.Catalog.Item.Query().Where(item.IDIn(episodeIDs...)).WithEpisodeInfo().All(ctx)
	if err != nil {
		return err
	}
	episodeByID := make(map[int64]*ent.Item, len(episodes))
	for _, row := range episodes {
		episodeByID[row.ID] = row
	}
	// The release a TV download imported names the file (OriginalReleaseTitle).
	releases := make(map[[2]string]string)
	imported, err := tx.Catalog.Download.Query().Where(download.PhaseEQ(download.PhaseImported), download.LibraryPathNEQ(""),
		download.RootFolderIDNotNil()).Order(ent.Desc(download.FieldID)).All(ctx)
	if err != nil {
		return err
	}
	for _, row := range imported {
		key := [2]string{valueOf(row.RootFolderID), row.LibraryPath}
		if _, ok := releases[key]; !ok {
			releases[key] = row.ReleaseTitle
		}
	}
	schemes := make(map[int64]gen.NamingScheme)
	kind := gen.RenamePlanEntryTV
	for _, file := range files {
		rootID := file.RootFolderID
		entry := renamePlanEntry{MediaFileId: int(file.ID), CurrentPath: filepath.ToSlash(file.Path), Kind: kind, RootId: rootID}
		ids := make([]int, len(file.EpisodeIDs))
		for i, id := range file.EpisodeIDs {
			ids[i] = int(id)
		}
		entry.EpisodeIds = &ids
		slot := slotByID[file.TitleSlotID]
		var scheme gen.NamingScheme
		invalid := slot == nil || slot.Edges.Title.MediaKind != title.MediaKindTv || slot.Edges.Title.EntityID == nil
		if !invalid {
			seriesID := int(*slot.Edges.Title.EntityID)
			entry.SeriesId = &seriesID
			cached, ok := schemes[slot.ID]
			if !ok {
				if cached, err = resolveTVScheme(ctx, tx.Catalog, slot); err != nil {
					cached = gen.NamingScheme{}
				}
				schemes[slot.ID] = cached
			}
			scheme = cached
			if scheme.Id != "" {
				entry.SchemeId = &scheme.Id
			}
			invalid = scheme.Id == "" || hasNamingErrors(namingIssues(namingscheme.KindTv, scheme.Templates, scheme.Options))
		}
		switch {
		case valueOf(file.Source) == catalogfile.SourceLibraryImport:
			blockRename(&entry, gen.AdoptedReadOnly)
		case file.State == catalogfile.StateMissing:
			blockRename(&entry, gen.Missing)
		case invalid:
			blockRename(&entry, gen.InvalidScheme)
		default:
			tv, ok := namingTVFile(slot, seriesByID[*slot.Edges.Title.EntityID], file, episodeByID)
			if !ok {
				blockRename(&entry, gen.InvalidScheme)
				break
			}
			tv.File.OriginalReleaseTitle = releases[[2]string{rootID, file.Path}]
			tv.File.MediaInfo = fileMediaInfo(ctx, tx.Catalog, file.CatalogFile)
			seasonFolder := slot.SeasonFolder
			if seasonFolder == nil {
				seasonFolder = slot.Edges.SlotDefinition.SeasonFolder
			}
			rest, _ := renderTVScheme(scheme, tv, seasonFolder == nil || *seasonFolder, path.Base(file.Path))
			proposed := ""
			if rest != "" && fs.ValidPath(slot.Path) && slot.Path != "." {
				proposed = slot.Path + "/" + rest
			}
			setProposed(&entry, proposed)
		}
		plan.Entries = append(plan.Entries, entry)
	}
	return nil
}

// namingTVFile builds the naming context of a TV file from its series and
// linked episodes. Every episode must be complete and in the series.
func namingTVFile(slot *ent.TitleSlot, series *ent.Entity, file store.TVFile, episodes map[int64]*ent.Item) (naming.TV, bool) {
	if series == nil || len(file.EpisodeIDs) == 0 {
		return naming.TV{}, false
	}
	tv := naming.TV{Series: naming.Series{Type: naming.SeriesStandard, Title: series.Title, Year: valueOf(series.Year)},
		File: naming.EpisodeFile{OriginalFilename: path.Base(file.Path)}}
	if kind := slot.Edges.Title.SeriesType; kind != nil {
		tv.Series.Type = naming.SeriesType(*kind)
	}
	for _, id := range file.EpisodeIDs {
		episode := episodes[id]
		if episode == nil || episode.Edges.EpisodeInfo == nil || episode.CatalogState == item.CatalogStateTombstoned {
			return naming.TV{}, false
		}
		info := episode.Edges.EpisodeInfo
		name := episode.Title
		if name == "" {
			name = "TBA"
		}
		tv.Episodes = append(tv.Episodes, naming.Episode{Season: info.SeasonNumber, Number: info.EpisodeNumber,
			Absolute: info.AbsoluteNumber, Title: name, AirDate: valueOf(info.AirDate)})
	}
	return tv, true
}

func setProposed(entry *renamePlanEntry, proposed string) {
	entry.ProposedPath = proposed
	switch proposed {
	case "":
		blockRename(entry, gen.EmptyPath)
	case entry.CurrentPath:
		entry.Status = gen.Unchanged
	default:
		entry.Status = gen.Rename
	}
}

// renameScope returns whether the caller may see an entry: movies in its
// library:read scope, TV files in a root of its TV library groups.
func renameScope(ctx context.Context, catalog *ent.Client) (func(renamePlanEntry) bool, error) {
	allMovies, movies, err := moviesInScope(ctx, catalog, "library:read")
	if err != nil {
		return nil, err
	}
	scope := access.ScopeFilter(requestPrincipal(ctx), "library:read")
	allTV, groups := scope.LibraryGroups(access.KindTV)
	tvRoots := map[string]bool{}
	if !allTV {
		roots, err := identity.GroupRootFolders(ctx, catalog, groups)
		if err != nil {
			return nil, err
		}
		for _, root := range roots {
			tvRoots[root] = true
		}
	}
	return func(entry renamePlanEntry) bool {
		if entry.Kind == gen.RenamePlanEntryTV {
			return allTV || tvRoots[entry.RootId]
		}
		return allMovies || movies[int64(entry.MovieId)]
	}, nil
}

func importedNamingDownloads(catalog *ent.Client) *ent.DownloadQuery {
	return catalog.Download.Query().Where(download.PhaseEQ(download.PhaseImported), download.LibraryPathNEQ(""), download.SourcePathNEQ(""), downloadrow.NotTVDownload()).
		Order(ent.Desc(download.FieldID))
}

func namingDownloadInputs(row *ent.Download) (string, string) {
	return filepath.Base(row.SourcePath), row.ReleaseTitle
}

func blockRename(entry *renamePlanEntry, reason gen.RenamePlanEntryReason) {
	entry.Status, entry.Reason = gen.Blocked, &reason
}

// renameCatalogCollision reports a proposed path that collides with another
// file's current or proposed path in the same root.
func renameCatalogCollision(entry renamePlanEntry, entries []renamePlanEntry) bool {
	for _, other := range entries {
		if entry.MediaFileId == other.MediaFileId || entry.RootId != other.RootId ||
			other.Reason != nil && *other.Reason == gen.AdoptedReadOnly {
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
		parent = path.Join(parent, part)
	}
	return false, nil
}
