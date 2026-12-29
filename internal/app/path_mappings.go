package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/pathmap"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpathmapping"
)

// Remote path mappings (DLD-024) are stored per client in the shared
// catalog, so every node applies the same ones. A client's paths are mapped
// to local paths once, when an observation is read from the client, and a
// save path or download root is mapped inversely when it is sent. Import and
// every other consumer only see local paths.

const (
	pathClientTorrent = downloadpathmapping.ClientTorrent
	pathClientNZBFast = downloadpathmapping.ClientNzbfast
)

func loadPathMap(ctx context.Context, catalog *ent.Client, client downloadpathmapping.Client) (pathmap.Map, error) {
	rows, err := catalog.DownloadPathMapping.Query().
		Where(downloadpathmapping.ClientEQ(client)).
		Order(ent.Asc(downloadpathmapping.FieldPosition)).All(ctx)
	if err != nil {
		return pathmap.Map{}, err
	}
	mappings := make([]pathmap.Mapping, 0, len(rows))
	for _, row := range rows {
		mappings = append(mappings, pathmap.Mapping{Remote: row.RemotePrefix, Local: row.LocalPrefix})
	}
	// Saved rows were validated; an invalid row fails closed.
	return pathmap.New(mappings)
}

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
	for _, client := range []downloadpathmapping.Client{pathClientTorrent, pathClientNZBFast} {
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
		for _, client := range []downloadpathmapping.Client{pathClientTorrent, pathClientNZBFast} {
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

// mappedTorrent applies a client's mappings to the torrent client contract:
// save paths are sent as remote paths, and listed and free-space paths are
// read back as local paths.
type mappedTorrent struct {
	torrentDownloader
	paths pathmap.Map
}

func withPathMap(client torrentDownloader, paths pathmap.Map) torrentDownloader {
	if paths.Empty() {
		return client
	}
	if r, ok := client.(rtorrentDownloader); ok {
		// rTorrent queries and deletes payload by path itself.
		r.paths = paths
		client = r
	}
	return mappedTorrent{torrentDownloader: client, paths: paths}
}

func (c mappedTorrent) Add(ctx context.Context, input qbittorrent.AddRequest) (string, error) {
	input.SavePath = c.paths.ToRemote(input.SavePath)
	return c.torrentDownloader.Add(ctx, input)
}

func (c mappedTorrent) List(ctx context.Context, category, hash string) ([]qbittorrent.Torrent, error) {
	torrents, err := c.torrentDownloader.List(ctx, category, hash)
	for i := range torrents {
		torrents[i].SavePath = c.paths.ToLocal(torrents[i].SavePath)
		torrents[i].ContentPath = c.paths.ToLocal(torrents[i].ContentPath)
	}
	return torrents, err
}

func (c mappedTorrent) FreeSpace(ctx context.Context) (qbittorrent.Space, error) {
	space, err := c.torrentDownloader.FreeSpace(ctx)
	space.DefaultSavePath = c.paths.ToLocal(space.DefaultSavePath)
	return space, err
}

// mappedNZBFast applies the NZBFast mappings, read from the catalog on each
// use so that a change on another node takes effect at once: the expected
// output directory is the remote form of the download root, and an
// observation's storage path is mapped to the local path.
type mappedNZBFast struct {
	*nzbfast.Client
	catalog *ent.Client
}

func (c mappedNZBFast) Verify(ctx context.Context, downloadRoot string) error {
	return c.VerifyForCategory(ctx, nzbfast.Category, downloadRoot)
}

func (c mappedNZBFast) VerifyForCategory(ctx context.Context, category, downloadRoot string) error {
	paths, err := loadPathMap(ctx, c.catalog, pathClientNZBFast)
	if err != nil {
		return err
	}
	return c.Client.VerifyForCategory(ctx, category, paths.ToRemote(downloadRoot))
}

func (c mappedNZBFast) Observe(ctx context.Context, marker, knownID string) (nzbfast.Observation, error) {
	observation, err := c.Client.Observe(ctx, marker, knownID)
	if err != nil || observation.Storage == "" {
		return observation, err
	}
	paths, err := loadPathMap(ctx, c.catalog, pathClientNZBFast)
	if err != nil {
		return nzbfast.Observation{}, err
	}
	observation.Storage = paths.ToLocal(observation.Storage)
	return observation, nil
}
