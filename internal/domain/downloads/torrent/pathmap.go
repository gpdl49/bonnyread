package torrent

import (
	"context"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/pathmap"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
)

// mappedTorrent applies a client's mappings to the torrent client contract:
// save paths are sent as remote paths, and listed and free-space paths are
// read back as local paths.
type mappedTorrent struct {
	Downloader
	paths pathmap.Map
}

func WithPathMap(client Downloader, paths pathmap.Map) Downloader {
	if paths.Empty() {
		return client
	}
	if r, ok := client.(rtorrentDownloader); ok {
		// rTorrent queries and deletes payload by path itself.
		r.paths = paths
		client = r
	}
	return mappedTorrent{Downloader: client, paths: paths}
}

// Optional operations take hashes, tags and file indexes. Files returns
// torrent-relative paths, so these calls don't translate download roots.
func (c mappedTorrent) TorrentCapabilities() dlclient.TorrentTransport {
	if source, ok := c.Downloader.(dlclient.TorrentCapabilitySource); ok {
		return source.TorrentCapabilities()
	}
	return c.Downloader
}

func (c mappedTorrent) Add(ctx context.Context, input qbittorrent.AddRequest) (string, error) {
	input.SavePath = c.paths.ToRemote(input.SavePath)
	return c.Downloader.Add(ctx, input)
}

func (c mappedTorrent) List(ctx context.Context, category, hash string) ([]qbittorrent.Torrent, error) {
	torrents, err := c.Downloader.List(ctx, category, hash)
	for i := range torrents {
		torrents[i].SavePath = c.paths.ToLocal(torrents[i].SavePath)
		torrents[i].ContentPath = c.paths.ToLocal(torrents[i].ContentPath)
	}
	return torrents, err
}

func (c mappedTorrent) FreeSpace(ctx context.Context) (qbittorrent.Space, error) {
	space, err := c.Downloader.FreeSpace(ctx)
	space.DefaultSavePath = c.paths.ToLocal(space.DefaultSavePath)
	return space, err
}
