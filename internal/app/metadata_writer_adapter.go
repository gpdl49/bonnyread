package app

import (
	"context"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing/metadatawriter"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackplacement"
)

// enqueueMetadata schedules the metadata writers in the Record transaction.
// Nothing is scheduled while every writer is disabled.
func (app *App) enqueueMetadata(ctx context.Context, tx *store.Tx, action string, itemID int64, target, owner, rootID string) error {
	enabled, err := importing.MetadataWritingEnabled(ctx, tx)
	if err != nil || !enabled {
		return err
	}
	_, err = app.enqueue(ctx, tx, workArgs{Action: action, ItemID: itemID, Target: target, Owner: owner, RootID: rootID}, 0)
	return err
}

// importedFiles returns the catalog files of the job's download or season pack.
func (work attempt) importedFiles(ctx context.Context) ([]int64, error) {
	catalog := work.app.store.Catalog
	targets, err := catalog.DownloadTarget.Query().
		Where(downloadtarget.DownloadIDEQ(work.job.Args.Target), downloadtarget.MediaFileIDNotNil()).All(ctx)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, target := range targets {
		ids = append(ids, *target.MediaFileID)
	}
	if work.job.Args.Action == importing.TVWriteMetadataAction {
		placements, err := catalog.TVPackPlacement.Query().
			Where(tvpackplacement.DownloadIDEQ(work.job.Args.Target), tvpackplacement.FileIDNotNil()).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, placed := range placements {
			ids = append(ids, *placed.FileID)
		}
	} else if len(ids) == 0 {
		// A download from before targets were kept names only its path.
		row, err := catalog.Download.Query().Where(download.IDEQ(work.job.Args.Target)).Only(ctx)
		if ent.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		ids, err = catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(work.job.Args.RootID),
			catalogfile.PathEQ(filepath.ToSlash(row.LibraryPath))).IDs(ctx)
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// loadSidecarSubject reads the ids, titles and dates of a file's movie or
// episodes. Descriptions, ratings, genres and images are never read.
func loadSidecarSubject(ctx context.Context, catalog *ent.Client, file *ent.CatalogFile) (importing.SidecarSubject, bool, error) {
	var none importing.SidecarSubject
	links, err := catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(file.ID)).
		WithItemSlot(func(query *ent.ItemSlotQuery) {
			query.WithItem(func(query *ent.ItemQuery) { query.WithEpisodeInfo() })
		}).All(ctx)
	if err != nil || len(links) == 0 {
		return none, false, err
	}
	placed := file.Edges.TitleSlot
	items := make([]*ent.Item, len(links))
	for i, link := range links {
		items[i] = link.Edges.ItemSlot.Edges.Item
	}
	switch items[0].Kind {
	case item.KindMovie:
		movie, err := sidecarItem(ctx, catalog, metadatawriter.ItemMovie, items[0])
		if err != nil {
			return none, false, err
		}
		if movie.Folder, err = movieFolder(ctx, catalog, file); err != nil {
			return none, false, err
		}
		return importing.SidecarSubject{Kind: metadatawriter.KindMovie, Item: movie, Files: []metadatawriter.Item{movie}}, true, nil
	case item.KindEpisode:
		entityID := placed.Edges.Title.EntityID
		if entityID == nil {
			return none, false, nil
		}
		row, err := catalog.Entity.Get(ctx, *entityID)
		if err != nil {
			return none, false, err
		}
		ids, err := externalIDs(ctx, catalog, externalid.EntityIDEQ(row.ID))
		if err != nil {
			return none, false, err
		}
		series := metadatawriter.Item{Type: metadatawriter.ItemSeries, Title: row.Title, IDs: ids}
		if row.Year != nil {
			series.Year = *row.Year
		}
		if strings.HasPrefix(file.Path, placed.Path+"/") {
			series.Folder = placed.Path
		}
		var episodes []metadatawriter.Item
		for _, node := range items {
			info := node.Edges.EpisodeInfo
			if node.Kind != item.KindEpisode || info == nil {
				continue
			}
			episode, err := sidecarItem(ctx, catalog, metadatawriter.ItemEpisode, node)
			if err != nil {
				return none, false, err
			}
			episode.Show, episode.Season, episode.Episode = row.Title, info.SeasonNumber, info.EpisodeNumber
			// The air date is the local calendar date; release_at is not.
			episode.Date, episode.Year = "", 0
			if info.AirDate != nil {
				episode.Date = *info.AirDate
			}
			episodes = append(episodes, episode)
		}
		slices.SortFunc(episodes, func(a, b metadatawriter.Item) int {
			return (a.Season-b.Season)*1_000_000 + a.Episode - b.Episode
		})
		return importing.SidecarSubject{Kind: metadatawriter.KindTV, Item: series, Files: episodes}, true, nil
	default:
		return none, false, nil
	}
}

func sidecarItem(ctx context.Context, catalog *ent.Client, kind metadatawriter.ItemType, node *ent.Item) (metadatawriter.Item, error) {
	ids, err := externalIDs(ctx, catalog, externalid.ItemIDEQ(node.ID))
	if err != nil {
		return metadatawriter.Item{}, err
	}
	out := metadatawriter.Item{Type: kind, Title: node.Title, IDs: ids}
	if node.ReleaseAt != nil {
		out.Year = node.ReleaseAt.UTC().Year()
		// A year or month precision has no day to report.
		if node.ReleasePrecision == item.ReleasePrecisionDay || node.ReleasePrecision == item.ReleasePrecisionInstant {
			out.Date = node.ReleaseAt.UTC().Format(time.DateOnly)
		}
	}
	return out, nil
}

func externalIDs(ctx context.Context, catalog *ent.Client, owner predicate.ExternalID) (metadatawriter.IDs, error) {
	var ids metadatawriter.IDs
	rows, err := catalog.ExternalID.Query().Where(externalid.StateEQ(externalid.StateActive), owner).All(ctx)
	for _, row := range rows {
		switch row.Provider {
		case "tmdb":
			ids.TMDB = row.Value
		case "tvdb":
			ids.TVDB = row.Value
		case "imdb":
			ids.IMDB = row.Value
		}
	}
	return ids, err
}

// movieFolder is the file's folder, unless it is the root itself or also holds
// another title's file.
func movieFolder(ctx context.Context, catalog *ent.Client, file *ent.CatalogFile) (string, error) {
	folder := path.Dir(file.Path)
	if folder == "." {
		return "", nil
	}
	shared, err := catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(file.RootFolderID),
		catalogfile.PathHasPrefix(folder+"/"),
		catalogfile.Or(catalogfile.TitleSlotIDIsNil(), catalogfile.TitleSlotIDNEQ(*file.TitleSlotID))).Exist(ctx)
	if err != nil || shared {
		return "", err
	}
	return folder, nil
}

func (work attempt) writeMetadata(ctx context.Context) error {
	return importing.WriteMetadata(ctx, work.app.store, work.app.rootMu.RLocker(), work.importedFiles, work.app.writeFileMetadata, work.complete)
}

func (app *App) writeFileMetadata(ctx context.Context, fileID int64, writers []metadatawriter.MetadataWriter) error {
	return importing.WriteFileMetadata(ctx, app.store, app.stateDir, fileID, writers, loadSidecarSubject,
		func(ctx context.Context, path string) error {
			return app.rootMu.Adoption().CheckWrite(ctx, path)
		}, app.SuppressWatch)
}

func (app *App) GetMetadataWriterSettings(ctx context.Context) (gen.MetadataWriterSettings, error) {
	values, err := importing.ReadMetadataWriterSettings(ctx, app.store.Catalog)
	return writerSettingsToWire(values), httpapi.ImportProblem(err)
}

func (app *App) ReplaceMetadataWriterSettings(ctx context.Context, input gen.MetadataWriterSettings) (gen.MetadataWriterSettings, error) {
	values := make([]importing.WriterSetting, 0, len(input.Writers))
	for _, value := range input.Writers {
		values = append(values, importing.WriterSetting{ID: value.Id, Enabled: value.Enabled})
	}
	values, err := importing.ReplaceMetadataWriterSettings(ctx, app.auditTransact, values)
	return writerSettingsToWire(values), httpapi.ImportProblem(err)
}

func writerSettingsToWire(values []importing.WriterSetting) gen.MetadataWriterSettings {
	if values == nil {
		return gen.MetadataWriterSettings{}
	}
	settings := gen.MetadataWriterSettings{Writers: make([]gen.MetadataWriterSetting, 0, len(values))}
	for _, value := range values {
		settings.Writers = append(settings.Writers, gen.MetadataWriterSetting{Id: value.ID, Enabled: value.Enabled})
	}
	return settings
}
