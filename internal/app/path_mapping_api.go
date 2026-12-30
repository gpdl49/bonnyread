package app

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpathmapping"
)

// Remote path mappings (DLD-024) are stored per client in the shared
// catalog, so every node applies the same ones. A client's paths are mapped
// to local paths once, when an observation is read from the client, and a
// save path or download root is mapped inversely when it is sent. Import and
// every other consumer only see local paths.

func (app *App) GetDownloadPathMappings(ctx context.Context) (gen.DownloadPathMappings, error) {
	rows, err := downloads.PathMappings(ctx, app.store.Catalog)
	if err != nil {
		return gen.DownloadPathMappings{}, err
	}
	body := gen.DownloadPathMappings{Items: make([]gen.DownloadPathMapping, 0, len(rows))}
	for _, row := range rows {
		body.Items = append(body.Items, gen.DownloadPathMapping{
			Client: gen.DownloadPathMappingClient(row.Client), RemotePrefix: row.RemotePrefix, LocalPrefix: row.LocalPrefix,
		})
	}
	return body, nil
}

func (app *App) ReplaceDownloadPathMappings(ctx context.Context, input gen.DownloadPathMappings) (gen.DownloadPathMappings, error) {
	mappings := make([]downloads.PathMapping, 0, len(input.Items))
	for _, item := range input.Items {
		mappings = append(mappings, downloads.PathMapping{Client: downloadpathmapping.Client(item.Client), RemotePrefix: item.RemotePrefix, LocalPrefix: item.LocalPrefix})
	}
	clean, err := downloads.ValidatePathMappings(mappings)
	if err != nil {
		return gen.DownloadPathMappings{}, problem(http.StatusUnprocessableEntity, "validation_failed", err.Error())
	}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := downloads.SavePathMappings(ctx, tx, clean); err != nil {
			return err
		}
		return outboundSettingsChange(audit, "download_path_mappings", "updated", "download_clients")
	})
	if err != nil {
		return gen.DownloadPathMappings{}, err
	}
	app.closeTorrentClient()
	return app.GetDownloadPathMappings(ctx)
}
