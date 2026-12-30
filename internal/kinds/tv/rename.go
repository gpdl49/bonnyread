package tv

import (
	"context"
	"io/fs"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackplacement"
)

type Naming struct{}

// RenameEntries adds the TV episode files, each rendered below its
// TitleSlot's series folder with the slot's resolved scheme (DOM-044).
func (Naming) RenameEntries(ctx context.Context, tx *store.Tx, plan *namingsvc.RenamePlan, owner *ent.Title) error {
	var scope []predicate.CatalogFile
	if owner != nil {
		scope = append(scope, catalogfile.HasTitleSlotWith(titleslot.TitleIDEQ(owner.ID)))
	}
	files, err := libraryrepo.TVFiles(ctx, tx.Catalog, scope...)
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
	identities, err := tx.Catalog.ExternalID.Query().Where(externalid.EntityIDIn(seriesIDs...),
		externalid.StateEQ(externalid.StateActive)).Order(externalid.ByID()).All(ctx)
	if err != nil {
		return err
	}
	idsBySeries := make(map[int64][]*ent.ExternalID)
	for _, id := range identities {
		idsBySeries[*id.EntityID] = append(idsBySeries[*id.EntityID], id)
	}
	episodes, err := tx.Catalog.Item.Query().Where(item.IDIn(episodeIDs...)).WithEpisodeInfo().All(ctx)
	if err != nil {
		return err
	}
	episodeByID := make(map[int64]*ent.Item, len(episodes))
	for _, row := range episodes {
		episodeByID[row.ID] = row
	}
	// Keep the original release and source name across repeated renames.
	releases := make(map[[2]string]*ent.Download)
	query := tx.Catalog.Download.Query().Where(download.PhaseEQ(download.PhaseImported))
	if owner != nil {
		query.Where(download.Or(
			download.HasTargetsWith(downloadtarget.HasItemSlotWith(itemslot.HasTitleSlotWith(titleslot.TitleIDEQ(owner.ID)))),
			download.HasTvPackWith(tvpackdownload.TitleSlotIDIn(slotIDs...)),
		))
	}
	imported, err := query.Order(ent.Desc(download.FieldID)).All(ctx)
	if err != nil {
		return err
	}
	byDownload := make(map[string]*ent.Download, len(imported))
	for _, row := range imported {
		byDownload[row.ID] = row
		key := [2]string{valueOf(row.RootFolderID), row.LibraryPath}
		if _, ok := releases[key]; !ok {
			releases[key] = row
		}
	}
	fileIDs := make([]int64, 0, len(files))
	for _, file := range files {
		fileIDs = append(fileIDs, file.ID)
	}
	packFiles, err := tx.Catalog.TVPackPlacement.Query().Where(tvpackplacement.FileIDIn(fileIDs...)).All(ctx)
	if err != nil {
		return err
	}
	packSources := make(map[int64]string, len(packFiles))
	for _, file := range packFiles {
		packSources[*file.FileID] = file.SourcePath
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
		if owner != nil && !invalid && (!scheme.Options.Rename || slot.Edges.RootFolder.ReadOnly) {
			continue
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
			for _, id := range idsBySeries[*slot.Edges.Title.EntityID] {
				switch id.Provider {
				case "tvdb":
					tv.Series.TVDBID, _ = strconv.Atoi(id.Value)
				case "tmdb":
					tv.Series.TMDbID, _ = strconv.Atoi(id.Value)
				case "imdb":
					tv.Series.IMDbID = id.Value
				case "tvmaze":
					tv.Series.TVMazeID, _ = strconv.Atoi(id.Value)
				}
			}
			row := releases[[2]string{rootID, file.Path}]
			if file.DownloadID != nil && byDownload[*file.DownloadID] != nil {
				row = byDownload[*file.DownloadID]
			}
			if row != nil {
				tv.File.OriginalReleaseTitle = row.ReleaseTitle
				if row.SourcePath != "" {
					tv.File.OriginalFilename = path.Base(row.SourcePath)
				}
			}
			if source := packSources[file.ID]; source != "" {
				tv.File.OriginalFilename = path.Base(source)
			}
			tv.File.MediaInfo = naming.FileMediaInfo(ctx, tx.Catalog, file.CatalogFile)
			seasonFolder := slot.SeasonFolder
			if seasonFolder == nil {
				seasonFolder = slot.Edges.SlotDefinition.SeasonFolder
			}
			rest, _ := namingsvc.RenderTVScheme(scheme, tv, seasonFolder == nil || *seasonFolder, path.Base(file.Path))
			proposed := ""
			if rest != "" && fs.ValidPath(slot.Path) && slot.Path != "." {
				folder := slot.Path
				if owner != nil {
					rendered, _ := naming.Render(scheme.Templates.ContainerFolder,
						naming.Context{Slot: naming.SlotContainerFolder, TV: &tv, Options: namingsvc.RendererOptions(scheme.Options)})
					if rendered != "" && rendered != "." && fs.ValidPath(rendered) && !strings.Contains(rendered, "/") {
						folder = path.Join(path.Dir(slot.Path), rendered)
						if folder != slot.Path {
							entry.Folder = &namingsvc.RenameFolder{SlotID: slot.ID, From: slot.Path, To: folder}
						}
					}
				}
				proposed = folder + "/" + rest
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
