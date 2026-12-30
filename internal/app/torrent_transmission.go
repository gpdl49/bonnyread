package app

import (
	"context"
	"errors"
	"math"
	"path"
	"slices"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/tracker"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/transmission"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

// transmissionMode is the stored torrent client mode that selects the
// Transmission RPC transport. The cookie, bearer and qui modes are
// qBittorrent WebAPI modes.
const transmissionMode qbittorrent.AuthMode = "transmission"

// newTorrentDownloader opens the transport that the stored mode selects.
// root is the local download root.
func newTorrentDownloader(config qbittorrent.Config, root string) (torrentDownloader, error) {
	if config.Mode != blackholeMode {
		metrics.Secrets.Add(config.Secret)
	}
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

// Stop, Start, Reannounce, AddTags, RemoveTags and SkipFiles are the embedded client's.
var (
	_ dlclient.TorrentStopper      = webAPIDownloader{}
	_ dlclient.TorrentTagger       = webAPIDownloader{}
	_ dlclient.TorrentFileSelector = webAPIDownloader{}
	_ dlclient.TorrentStopper      = transmissionDownloader{}
	_ dlclient.TorrentTagger       = transmissionDownloader{}
	_ dlclient.TorrentFileSelector = transmissionDownloader{}
	_ dlclient.TorrentReannouncer  = webAPIDownloader{}
	_ dlclient.TorrentReannouncer  = transmissionDownloader{}
	_ dlclient.TorrentReannouncer  = (*delugeDownloader)(nil)
	_ dlclient.TorrentReannouncer  = rtorrentDownloader{}
)

func (c webAPIDownloader) Files(ctx context.Context, hash string) ([]dlclient.File, error) {
	files, err := c.Client.Files(ctx, hash)
	if err != nil {
		return nil, err
	}
	out := make([]dlclient.File, 0, len(files))
	for _, file := range files {
		out = append(out, dlclient.File{Index: file.Index, Path: file.Name, Size: file.Size})
	}
	return out, nil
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

func (c transmissionDownloader) Stop(ctx context.Context, hash string) error {
	return c.rpc.Stop(ctx, hash)
}
func (c transmissionDownloader) Reannounce(ctx context.Context, hash string) error {
	return c.rpc.Reannounce(ctx, hash)
}
func (c transmissionDownloader) Start(ctx context.Context, hash string) error {
	return c.rpc.Start(ctx, hash)
}

// AddTags adds labels next to the category label, which identifies the
// torrent's listing scope and is never removed (DLD-022).
func (c transmissionDownloader) AddTags(ctx context.Context, hash string, tags []string) error {
	return c.editLabels(ctx, hash, func(labels []string) []string {
		for _, tag := range tags {
			if !slices.Contains(labels, tag) {
				labels = append(labels, tag)
			}
		}
		return labels
	})
}

// RemoveTags removes labels; the category label stays.
func (c transmissionDownloader) RemoveTags(ctx context.Context, hash string, tags []string) error {
	return c.editLabels(ctx, hash, func(labels []string) []string {
		return slices.DeleteFunc(labels, func(label string) bool { return label != qbittorrent.Category && slices.Contains(tags, label) })
	})
}

func (c transmissionDownloader) editLabels(ctx context.Context, hash string, edit func([]string) []string) error {
	found, err := c.rpc.List(ctx, "", hash)
	if err != nil {
		return err
	}
	if len(found) != 1 {
		// An absent torrent has nothing to label.
		return nil
	}
	current := slices.Clone(found[0].Labels)
	next := edit(slices.Clone(current))
	if slices.Equal(current, next) {
		return nil
	}
	return c.rpc.SetLabels(ctx, hash, next)
}

func (c transmissionDownloader) Files(ctx context.Context, hash string) ([]dlclient.File, error) {
	files, err := c.rpc.Files(ctx, hash)
	if err != nil {
		return nil, err
	}
	out := make([]dlclient.File, 0, len(files))
	for _, file := range files {
		out = append(out, dlclient.File{Index: file.Index, Path: file.Name, Size: file.Size})
	}
	return out, nil
}

func (c transmissionDownloader) SkipFiles(ctx context.Context, hash string, indexes []int) error {
	return c.rpc.Skip(ctx, hash, indexes)
}

// Transmission's ETA sentinels (rpc-spec: TR_ETA_NOT_AVAIL, TR_ETA_UNKNOWN).
const (
	transmissionETANotAvailable = -1
	transmissionETAUnknown      = -2
)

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
		DownRate: max(item.DownRate, 0), UpRate: max(item.UpRate, 0), LastActivity: max(item.LastActivity, 0),
	}
	switch {
	case item.ETA == transmissionETAUnknown:
		torrent.ETA = qbittorrent.InfiniteETA
	case item.ETA > 0:
		torrent.ETA = item.ETA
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
	announces := make([]tracker.Announce, 0, len(item.Trackers))
	for _, stat := range item.Trackers {
		torrent.Seeds = max(torrent.Seeds, stat.Seeders)
		torrent.Leechers = max(torrent.Leechers, stat.Leechers)
		message := stat.LastAnnounceResult
		if stat.LastAnnounceTimedOut && message == "" {
			message = "timed out"
		}
		announces = append(announces, tracker.Announce{Contacted: stat.HasAnnounced, Working: stat.LastAnnounceSucceeded, Message: message})
	}
	torrent.Tracker = string(tracker.Summarise(announces))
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
