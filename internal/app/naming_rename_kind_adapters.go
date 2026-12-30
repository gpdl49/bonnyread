package app

import (
	"context"
	"io/fs"
	"path"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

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

// movieRenameEntries adds the movie files, rendered with the default movie
// root's scheme, and returns that scheme's id.
func movieRenameEntries(ctx context.Context, engine releaseparser.Engine, tx *store.Tx, plan *namingsvc.RenamePlan) (string, error) {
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
		case valueOf(file.Source) == catalogfile.SourceLibraryImport || movie != nil && !movie.Monitored:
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
			movieNaming := namingMovie(engine, movie, release)
			movieNaming.MediaInfo = naming.FileMediaInfo(ctx, tx.Catalog, file.CatalogFile)
			proposed, _ := namingsvc.RenderMovieScheme(scheme, movieNaming, name)
			namingsvc.SetProposed(&entry, proposed)
		}
		plan.Entries = append(plan.Entries, entry)
	}
	return scheme.Id, nil
}

// tvRenameEntries adds the TV episode files, each rendered below its
// TitleSlot's series folder with the slot's resolved scheme (DOM-044).
func tvRenameEntries(ctx context.Context, tx *store.Tx, plan *namingsvc.RenamePlan) error {
	files, err := libraryrepo.TVFiles(ctx, tx.Catalog)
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
	schemes := make(map[int64]namingsvc.NamingScheme)
	kind := namingsvc.RenamePlanEntryTV
	for _, file := range files {
		rootID := file.RootFolderID
		entry := namingsvc.RenamePlanEntry{MediaFileId: int(file.ID), CurrentPath: filepath.ToSlash(file.Path), Kind: kind, RootId: rootID}
		ids := make([]int, len(file.EpisodeIDs))
		for i, id := range file.EpisodeIDs {
			ids[i] = int(id)
		}
		entry.EpisodeIds = &ids
		slot := slotByID[file.TitleSlotID]
		var scheme namingsvc.NamingScheme
		invalid := slot == nil || slot.Edges.Title.MediaKind != title.MediaKindTv || slot.Edges.Title.EntityID == nil
		if !invalid {
			seriesID := int(*slot.Edges.Title.EntityID)
			entry.SeriesId = &seriesID
			cached, ok := schemes[slot.ID]
			if !ok {
				if cached, err = namingsvc.ResolveTVScheme(ctx, tx.Catalog, slot); err != nil {
					cached = namingsvc.NamingScheme{}
				}
				schemes[slot.ID] = cached
			}
			scheme = cached
			if scheme.Id != "" {
				entry.SchemeId = &scheme.Id
			}
			invalid = scheme.Id == "" || namingsvc.HasNamingErrors(namingsvc.NamingIssues(namingscheme.KindTv, scheme.Templates, scheme.Options))
		}
		switch {
		case valueOf(file.Source) == catalogfile.SourceLibraryImport:
			namingsvc.BlockRename(&entry, namingsvc.AdoptedReadOnly)
		case file.State == catalogfile.StateMissing:
			namingsvc.BlockRename(&entry, namingsvc.Missing)
		case invalid:
			namingsvc.BlockRename(&entry, namingsvc.InvalidScheme)
		default:
			tv, ok := namingTVFile(slot, seriesByID[*slot.Edges.Title.EntityID], file, episodeByID)
			if !ok {
				namingsvc.BlockRename(&entry, namingsvc.InvalidScheme)
				break
			}
			tv.File.OriginalReleaseTitle = releases[[2]string{rootID, file.Path}]
			tv.File.MediaInfo = naming.FileMediaInfo(ctx, tx.Catalog, file.CatalogFile)
			seasonFolder := slot.SeasonFolder
			if seasonFolder == nil {
				seasonFolder = slot.Edges.SlotDefinition.SeasonFolder
			}
			rest, _ := namingsvc.RenderTVScheme(scheme, tv, seasonFolder == nil || *seasonFolder, path.Base(file.Path))
			proposed := ""
			if rest != "" && fs.ValidPath(slot.Path) && slot.Path != "." {
				proposed = slot.Path + "/" + rest
			}
			namingsvc.SetProposed(&entry, proposed)
		}
		plan.Entries = append(plan.Entries, entry)
	}
	return nil
}

// namingTVFile builds the naming context of a TV file from its series and
// linked episodes. Every episode must be complete and in the series.
func namingTVFile(slot *ent.TitleSlot, series *ent.Entity, file libraryrepo.TVFile, episodes map[int64]*ent.Item) (naming.TV, bool) {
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

func renameScope(ctx context.Context, catalog *ent.Client) (func(namingsvc.RenamePlanEntry) bool, error) {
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
	return func(entry namingsvc.RenamePlanEntry) bool {
		if entry.Kind == namingsvc.RenamePlanEntryTV {
			return allTV || tvRoots[entry.RootId]
		}
		return allMovies || movies[int64(entry.MovieId)]
	}, nil
}
