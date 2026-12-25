package app

import (
	"context"
	"errors"
	"math"
	"path"

	"github.com/gpdl49/bonnyread/internal/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/downloads/transmission"
)

// transmissionMode is the stored torrent client mode that selects the
// Transmission RPC transport. The cookie, bearer and qui modes are
// qBittorrent WebAPI modes.
const transmissionMode qbittorrent.AuthMode = "transmission"

// newTorrentDownloader opens the transport that the stored mode selects.
// root is the local download root.
func newTorrentDownloader(config qbittorrent.Config, root string) (torrentDownloader, error) {
	switch config.Mode {
	case delugeMode:
		return newDelugeDownloader(config)
	case rtorrentMode:
		return newRTorrentDownloader(config, root)
	case blackholeMode:
		// A blackhole is opened from its saved binding (torrentClient).
		return nil, errBlackholeClient
	}
	if config.Mode != transmissionMode {
		client, err := qbittorrent.New(config)
		if err != nil {
			return nil, err
		}
		return webAPIDownloader{client}, nil
	}
	// An empty secret means "not configured" to the settings store, so the
	// managed client requires RPC authentication.
	if config.User == "" || config.Secret == "" {
		return nil, transmission.ErrConfig
	}
	client, err := transmission.New(transmission.Config{URL: config.URL, User: config.User, Secret: config.Secret})
	if err != nil {
		return nil, err
	}
	return transmissionDownloader{client}, nil
}

// webAPIDownloader is the qBittorrent client. Its add response carries no hash.
type webAPIDownloader struct{ *qbittorrent.Client }

func (c webAPIDownloader) Add(ctx context.Context, input qbittorrent.AddRequest) (string, error) {
	return "", c.Client.Add(ctx, input)
}

// transmissionDownloader translates Transmission RPC to the client contract of
// the torrent lifecycle, which uses the qBittorrent state vocabulary.
type transmissionDownloader struct{ rpc *transmission.Client }

func (c transmissionDownloader) CloseIdleConnections() { c.rpc.CloseIdleConnections() }

func (c transmissionDownloader) Version(ctx context.Context) (string, error) {
	return c.rpc.Version(ctx)
}

// EnsureCategory checks RPC compatibility. Labels need no registration.
func (c transmissionDownloader) EnsureCategory(ctx context.Context, _ string) error {
	return c.rpc.Health(ctx)
}

func (c transmissionDownloader) Add(ctx context.Context, input qbittorrent.AddRequest) (string, error) {
	added, err := c.rpc.Add(ctx, transmission.AddRequest{
		URL: input.URL, File: input.File, Category: input.Category, SavePath: input.SavePath,
	})
	switch {
	case errors.Is(err, transmission.ErrRejected), errors.Is(err, transmission.ErrConfig):
		return "", qbittorrent.ErrRejected
	case err != nil:
		return "", err
	case added.Duplicate:
		// A Download sends one add only, so an existing torrent belongs to
		// someone else. Its hash must not reach the Download, or the seeding
		// manager could remove it.
		return "", qbittorrent.ErrRejected
	}
	return added.Hash, nil
}

func (c transmissionDownloader) List(ctx context.Context, category, hash string) ([]qbittorrent.Torrent, error) {
	found, err := c.rpc.List(ctx, category, hash)
	if err != nil {
		return nil, err
	}
	torrents := make([]qbittorrent.Torrent, 0, len(found))
	for _, item := range found {
		torrents = append(torrents, transmissionTorrent(item, category))
	}
	return torrents, nil
}

func (c transmissionDownloader) FreeSpace(ctx context.Context) (qbittorrent.Space, error) {
	space, err := c.rpc.FreeSpace(ctx)
	return qbittorrent.Space{DefaultSavePath: space.DefaultSavePath, Available: space.Available}, err
}

func (c transmissionDownloader) Remove(ctx context.Context, hash string, deleteData bool) error {
	return c.rpc.Remove(ctx, hash, deleteData)
}

func transmissionTorrent(item transmission.Torrent, category string) qbittorrent.Torrent {
	metadata := item.MetadataProgress != nil && *item.MetadataProgress == 1
	torrent := qbittorrent.Torrent{
		Hash: item.Hash, Category: category, SavePath: item.SavePath,
		State:    transmissionState(item, metadata),
		Progress: item.Progress, Remaining: item.Remaining,
		// Transmission reports -1 or -2 when a ratio is not available or
		// infinite. Neither one proves that a seed obligation is met.
		Ratio: math.Max(item.Ratio, 0), SeedingTime: item.SeedingTime,
		Downloaded: item.Downloaded, Size: item.Wanted,
	}
	if metadata {
		// Before the metadata arrives a magnet always reports "not private",
		// and a known public torrent may lose its data when it fails.
		torrent.Private = item.Private
	}
	// The name is the payload's top-level entry under the save path.
	if item.Name != "" && item.Name != "." && item.Name != ".." && path.Base(item.Name) == item.Name {
		torrent.ContentPath = path.Join(item.SavePath, item.Name)
	}
	for _, tracker := range item.Trackers {
		torrent.Seeds = max(torrent.Seeds, tracker.Seeders)
		torrent.Leechers = max(torrent.Leechers, tracker.Leechers)
	}
	return torrent
}

func transmissionState(item transmission.Torrent, metadata bool) string {
	// Tracker warnings and errors are often temporary. The no-progress clock
	// covers them.
	if item.Error == transmission.LocalError {
		return "error"
	}
	complete := metadata && item.Progress != nil && *item.Progress == 1 && item.Remaining != nil && *item.Remaining == 0
	switch *item.Activity {
	case transmission.CheckQueued, transmission.Checking:
		if complete {
			return "checkingUP"
		}
		return "checkingDL"
	case transmission.DownloadQueued:
		return "queuedDL"
	case transmission.Downloading:
		if !metadata {
			return "metaDL"
		}
		return "downloading"
	case transmission.SeedQueued:
		if complete {
			return "queuedUP"
		}
	case transmission.Seeding:
		if complete {
			return "uploading"
		}
	case transmission.Stopped:
		if complete {
			return "stoppedUP"
		}
		return "stoppedDL"
	}
	return "unknown"
}
