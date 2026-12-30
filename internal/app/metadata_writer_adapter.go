package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"

	httpapi "github.com/gpdl49/bonnyread/internal/api"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing/metadatawriter"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// enqueueMetadata schedules the metadata writers in the Record transaction.
// Nothing is scheduled while every writer is disabled.
func (app *App) enqueueMetadata(ctx context.Context, tx *store.Tx, action string, itemID int64, target, owner, rootID string) error {
	enabled, err := importing.MetadataWritingEnabled(ctx, tx)
	if err != nil || !enabled {
		return err
	}
	_, err = app.enqueue(ctx, tx, workflow.Args{Action: action, ItemID: itemID, Target: target, Owner: owner, RootID: rootID}, 0)
	return err
}

func (app *App) writeFileMetadata(ctx context.Context, fileID int64, writers []metadatawriter.MetadataWriter) error {
	return importing.WriteFileMetadata(ctx, app.store, app.stateDir, fileID, writers, importing.NewSidecarSubjects(moviework.Sidecar{}, tv.Sidecar{}),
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
