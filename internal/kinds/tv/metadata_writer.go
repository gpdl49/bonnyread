package tv

import (
	"context"
	"slices"
	"strings"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/importing/metadatawriter"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackplacement"
)

// enqueueMetadata schedules the metadata writers in the Record transaction.
// Nothing is scheduled while every writer is disabled.
// For packs the writer reads the files linked to every gain episode.
func (work *DownloadAttempt) ImportedFiles(ctx context.Context) ([]int64, error) {
	args := work.Job.Args
	var packFiles func(context.Context, *ent.Client, string) ([]int64, error)
	if args.Action == importing.TVWriteMetadataAction {
		packFiles = metadataPackFiles
	}
	return importing.ImportedFiles(ctx, work.search.db.Catalog, args.Target, args.RootID, packFiles)
}

func metadataPackFiles(ctx context.Context, catalog *ent.Client, target string) ([]int64, error) {
	placements, err := catalog.TVPackPlacement.Query().
		Where(tvpackplacement.DownloadIDEQ(target), tvpackplacement.FileIDNotNil()).All(ctx)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, placed := range placements {
		ids = append(ids, *placed.FileID)
	}
	return ids, nil
}

func SidecarSubject(ctx context.Context, catalog *ent.Client, file *ent.CatalogFile, placed *ent.TitleSlot, items []*ent.Item,
	sidecarItem func(context.Context, *ent.Client, metadatawriter.ItemType, *ent.Item) (metadatawriter.Item, error),
	externalIDs func(context.Context, *ent.Client, predicate.ExternalID) (metadatawriter.IDs, error)) (importing.SidecarSubject, bool, error) {
	var none importing.SidecarSubject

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
}

func (work *DownloadAttempt) WriteMetadata(ctx context.Context) error {
	return importing.WriteMetadata(ctx, work.search.db, work.roots.RLocker(), work.ImportedFiles, work.ports.WriteFileMetadata, work.complete)
}
