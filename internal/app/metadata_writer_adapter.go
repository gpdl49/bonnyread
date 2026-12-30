package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"
	"time"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"

	httpapi "github.com/gpdl49/bonnyread/internal/api"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing/metadatawriter"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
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
		return moviework.SidecarSubject(ctx, catalog, file, items[0], sidecarItem)
	case item.KindEpisode:
		return tv.SidecarSubject(ctx, catalog, file, placed, items, sidecarItem, externalIDs)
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

// R8d composes the shared action and both metadata implementations.
func (work attempt) writeMetadata(ctx context.Context) error {
	if work.job.Args.Action != importing.TVWriteMetadataAction {
		return work.movieAttempt().WriteMetadata(ctx, work.app.writeFileMetadata)
	}
	return work.tvAttempt().WriteMetadata(ctx)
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
