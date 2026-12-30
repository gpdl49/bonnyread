package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/pathmap"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpathmapping"
)

// Remote path mappings (DLD-024) are stored per client in the shared
// catalog, so every node applies the same ones. A client's paths are mapped
// to local paths once, when an observation is read from the client, and a
// save path or download root is mapped inversely when it is sent. Import and
// every other consumer only see local paths.

func (app *App) GetDownloadPathMappings(ctx context.Context) (gen.DownloadPathMappings, error) {
	rows, err := app.store.Catalog.DownloadPathMapping.Query().
		Order(ent.Asc(downloadpathmapping.FieldClient), ent.Asc(downloadpathmapping.FieldPosition)).All(ctx)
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
	byClient := map[downloadpathmapping.Client][]pathmap.Mapping{}
	for _, item := range input.Items {
		client := downloadpathmapping.Client(item.Client)
		if downloadpathmapping.ClientValidator(client) != nil {
			return gen.DownloadPathMappings{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Choose torrent or nzbfast for each mapping.")
		}
		byClient[client] = append(byClient[client], pathmap.Mapping{Remote: item.RemotePrefix, Local: item.LocalPrefix})
	}
	clean := map[downloadpathmapping.Client]pathmap.Map{}
	for _, client := range []downloadpathmapping.Client{torrenttransport.PathClientTorrent, torrenttransport.PathClientNZBFast} {
		mapped, err := pathmap.New(byClient[client])
		switch {
		case errors.Is(err, pathmap.ErrTooMany):
			return gen.DownloadPathMappings{}, problem(http.StatusUnprocessableEntity, "validation_failed", fmt.Sprintf("Enter at most %d mappings per client.", pathmap.MaxMappings))
		case errors.Is(err, pathmap.ErrDuplicate):
			return gen.DownloadPathMappings{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Each remote prefix and each local prefix may appear only once per client.")
		case err != nil:
			return gen.DownloadPathMappings{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Enter absolute paths without '.' or '..' segments. Remote prefixes use '/' separators.")
		}
		clean[client] = mapped
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if _, err := tx.Catalog.DownloadPathMapping.Delete().Exec(ctx); err != nil {
			return err
		}
		for _, client := range []downloadpathmapping.Client{torrenttransport.PathClientTorrent, torrenttransport.PathClientNZBFast} {
			for position, item := range clean[client].Mappings() {
				if err := tx.Catalog.DownloadPathMapping.Create().
					SetID(fmt.Sprintf("%s/%d", client, position)).SetClient(client).SetPosition(position).
					SetRemotePrefix(item.Remote).SetLocalPrefix(item.Local).Exec(ctx); err != nil {
					return err
				}
			}
		}
		return outboundSettingsChange(audit, "download_path_mappings", "updated", "download_clients")
	})
	if err != nil {
		return gen.DownloadPathMappings{}, err
	}
	app.closeTorrentClient()
	return app.GetDownloadPathMappings(ctx)
}
