package torrent

import (
	"context"
	"errors"
	"path"
	"path/filepath"
	"sync"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/deluge"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
)

// DelugeMode selects the Deluge 2 Web JSON-RPC transport. The URL is the Web
// UI base URL and the secret is the Web UI password.
const DelugeMode qbittorrent.AuthMode = "deluge"

func NewDelugeDownloader(config qbittorrent.Config) (*delugeDownloader, error) {
	if config.Secret == "" || config.User != "" {
		return nil, deluge.ErrConfig
	}
	client, err := deluge.New(config.URL)
	if err != nil {
		return nil, err
	}
	return &delugeDownloader{client: client, secret: config.Secret}, nil
}

// delugeDownloader translates the Deluge Web API to the client contract of
// the torrent lifecycle. Deluge has no categories here: the lifecycle
// identifies its torrents by info hash and save path (DLD-022, DLD-034).
type delugeDownloader struct {
	client  *deluge.Client
	secret  string
	mu      sync.Mutex
	session *deluge.Session
}

// with runs call in a Web session and signs in again once after the session
// expires. An add whose outcome is unknown is never replayed.
func (c *delugeDownloader) with(ctx context.Context, call func(*deluge.Session) error) error {
	c.mu.Lock()
	session := c.session
	c.mu.Unlock()
	for attempt := 0; ; attempt++ {
		if session == nil {
			var err error
			if session, err = c.client.Login(ctx, c.secret); err != nil {
				return err
			}
			c.mu.Lock()
			c.session = session
			c.mu.Unlock()
		}
		err := call(session)
		if attempt > 0 || !errors.Is(err, deluge.ErrAuth) || errors.Is(err, deluge.ErrUnknown) {
			return err
		}
		session = nil
	}
}

func (c *delugeDownloader) CloseIdleConnections() { c.client.CloseIdleConnections() }

func (c *delugeDownloader) Version(ctx context.Context) (version string, err error) {
	err = c.with(ctx, func(s *deluge.Session) error {
		if err := s.Health(ctx); err != nil {
			return err
		}
		version, err = s.Version(ctx)
		return err
	})
	return version, err
}

// EnsureCategory checks that the Web UI is connected to its daemon.
func (c *delugeDownloader) EnsureCategory(ctx context.Context, _ string) error {
	return c.with(ctx, func(s *deluge.Session) error { return s.Health(ctx) })
}

func (c *delugeDownloader) Add(ctx context.Context, input qbittorrent.AddRequest) (hash string, err error) {
	// The save path is already mapped to the path Deluge sees (DLD-024).
	dir := filepath.ToSlash(input.SavePath)
	err = c.with(ctx, func(s *deluge.Session) error {
		if input.URL != "" {
			hash, err = s.AddMagnetTo(ctx, input.URL, dir)
		} else {
			hash, err = s.AddFileTo(ctx, input.File, dir)
		}
		return err
	})
	switch {
	case errors.Is(err, deluge.ErrUnknown):
		return "", err
	case errors.Is(err, deluge.ErrDuplicate), errors.Is(err, deluge.ErrConfig):
		// An existing torrent belongs to someone else (see Transmission).
		return "", qbittorrent.ErrRejected
	}
	return hash, err
}

func (c *delugeDownloader) List(ctx context.Context, category, hash string) ([]qbittorrent.Torrent, error) {
	var found []deluge.Status
	err := c.with(ctx, func(s *deluge.Session) (err error) {
		found, err = s.Statuses(ctx, hash)
		return err
	})
	if err != nil {
		return nil, err
	}
	torrents := make([]qbittorrent.Torrent, 0, len(found))
	for _, item := range found {
		torrents = append(torrents, DelugeSnapshot(item, category))
	}
	return torrents, nil
}

func (c *delugeDownloader) FreeSpace(ctx context.Context) (space qbittorrent.Space, err error) {
	err = c.with(ctx, func(s *deluge.Session) (err error) {
		space.DefaultSavePath, space.Available, err = s.FreeSpace(ctx)
		return err
	})
	return space, err
}

func (c *delugeDownloader) Remove(ctx context.Context, hash string, deleteData bool) error {
	return c.with(ctx, func(s *deluge.Session) error { return s.Remove(ctx, hash, deleteData) })
}

// Stop pauses one torrent (DLD-017).
func (c *delugeDownloader) Stop(ctx context.Context, hash string) error {
	return c.with(ctx, func(s *deluge.Session) error { return s.Pause(ctx, hash) })
}

// Reannounce announces one torrent again (DLD-102).
func (c *delugeDownloader) Reannounce(ctx context.Context, hash string) error {
	return c.with(ctx, func(s *deluge.Session) error { return s.Reannounce(ctx, hash) })
}

// Start resumes one torrent.
func (c *delugeDownloader) Start(ctx context.Context, hash string) error {
	return c.with(ctx, func(s *deluge.Session) error { return s.Resume(ctx, hash) })
}

// Files lists one torrent's files; a magnet without metadata has none.
func (c *delugeDownloader) Files(ctx context.Context, hash string) ([]dlclient.File, error) {
	var found []deluge.File
	err := c.with(ctx, func(s *deluge.Session) (err error) {
		found, err = s.Files(ctx, hash)
		return err
	})
	if err != nil {
		return nil, err
	}
	files := make([]dlclient.File, 0, len(found))
	for _, file := range found {
		files = append(files, dlclient.File{Index: file.Index, Path: file.Path, Size: file.Size})
	}
	return files, nil
}

// SkipFiles stops one torrent from downloading the given file indexes.
func (c *delugeDownloader) SkipFiles(ctx context.Context, hash string, indexes []int) error {
	return c.with(ctx, func(s *deluge.Session) error { return s.SkipFiles(ctx, hash, indexes) })
}

func DelugeSnapshot(item deluge.Status, category string) qbittorrent.Torrent {
	finished := item.Finished != nil && *item.Finished
	metadata := item.Private != nil
	torrent := qbittorrent.Torrent{
		Hash: item.Hash, Category: category, SavePath: item.SavePath, State: delugeState(item.State, finished, metadata),
		Progress: item.Progress, Ratio: item.Ratio, SeedingTime: item.SeedingTime,
		Downloaded: item.Done, Size: item.Wanted, Seeds: item.Seeds, Leechers: item.Peers, Private: item.Private,
		DownRate: item.DownRate, UpRate: item.UpRate, ETA: delugeETA(item), Tracker: string(item.Tracker),
	}
	if item.SinceTransfer != nil {
		torrent.LastActivity = max(time.Now().Unix()-*item.SinceTransfer, 0)
	}
	if item.Wanted > 0 || metadata {
		remaining := max(item.Wanted-item.Done, 0)
		torrent.Remaining = &remaining
	}
	// The name is the payload's top-level entry under the save path.
	if item.Name != "" && item.Name != "." && item.Name != ".." && path.Base(item.Name) == item.Name && path.IsAbs(item.SavePath) {
		torrent.ContentPath = path.Join(item.SavePath, item.Name)
	}
	return torrent
}

// delugeETA reports an ETA for a downloading torrent only: for a seed Deluge
// estimates the time to its stop ratio. A zero ETA with no rate, and -1 for
// over a year, both mean Deluge cannot estimate one (DLD-064).
func delugeETA(item deluge.Status) int64 {
	switch {
	case item.State != "Downloading":
		return 0
	case item.ETA < 0 || (item.ETA == 0 && item.DownRate == 0):
		return qbittorrent.InfiniteETA
	}
	return min(item.ETA, qbittorrent.InfiniteETA)
}

// delugeState maps a Deluge 2 torrent state to the qBittorrent vocabulary of
// the lifecycle. Deluge reports Error for local errors only; tracker errors
// leave the state unchanged and are covered by the no-progress clock.
func delugeState(state string, finished, metadata bool) string {
	switch state {
	case "Error":
		return "error"
	case "Checking":
		if finished {
			return "checkingUP"
		}
		return "checkingDL"
	case "Allocating":
		return "allocating"
	case "Moving":
		return "moving"
	case "Queued":
		if finished {
			return "queuedUP"
		}
		return "queuedDL"
	case "Downloading":
		if !metadata {
			return "metaDL"
		}
		return "downloading"
	case "Seeding":
		return "uploading"
	case "Paused":
		if finished {
			return "stoppedUP"
		}
		return "stoppedDL"
	}
	return "unknown"
}
