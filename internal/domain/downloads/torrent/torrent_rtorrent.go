package torrent

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/pathmap"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/tracker"
)

// RTorrentMode selects an rTorrent 0.9.8 HTTP XML-RPC gateway. The URL is the
// full endpoint (for example https://host/RPC2). Basic credentials are
// optional and need HTTPS or a loopback endpoint.
const RTorrentMode qbittorrent.AuthMode = "rtorrent"

var ErrRTorrentFreeSpace = errors.New("rTorrent has no managed torrent to report free space for")

func NewRTorrentDownloader(config qbittorrent.Config, root string) (Downloader, error) {
	client, err := rtorrent.New(config.URL, config.User, config.Secret)
	if err != nil {
		return nil, err
	}
	return rtorrentDownloader{rpc: client, root: root}, nil
}

// rtorrentDownloader translates rTorrent XML-RPC to the client contract of
// the torrent lifecycle. rTorrent has no categories here: the lifecycle
// identifies its torrents by info hash and save path (DLD-022, DLD-034).
// root is the local download root, used to delete data that rTorrent never
// deletes itself. paths maps between rTorrent's paths and local ones
// (DLD-024); mappedTorrent maps the paths of the client contract.
type rtorrentDownloader struct {
	rpc   *rtorrent.Client
	root  string
	paths pathmap.Map
}

func (c rtorrentDownloader) CloseIdleConnections() { c.rpc.CloseIdleConnections() }

func (c rtorrentDownloader) Version(ctx context.Context) (string, error) {
	if err := c.rpc.Negotiate(ctx); err != nil {
		return "", err
	}
	return rtorrent.Version, nil
}

// EnsureCategory checks the daemon version. Directories need no registration.
func (c rtorrentDownloader) EnsureCategory(ctx context.Context, _ string) error {
	return c.rpc.Negotiate(ctx)
}

func (c rtorrentDownloader) Add(ctx context.Context, input qbittorrent.AddRequest) (string, error) {
	// The save path is <root>/<category>/<Download UUID>, already mapped to
	// the path rTorrent sees (DLD-024).
	dir := filepath.ToSlash(input.SavePath)
	root, attempt := path.Dir(dir), path.Base(dir)
	var hash string
	var err error
	if input.URL != "" {
		var ok bool
		if hash, ok = metainfo.MagnetHash(input.URL); !ok {
			return "", qbittorrent.ErrRejected
		}
		hash, err = c.rpc.AddMagnetStarted(ctx, input.URL, hash, root, attempt)
	} else {
		verified, identifyErr := metainfo.Identify(bytes.NewReader(input.File))
		if identifyErr != nil {
			return "", qbittorrent.ErrRejected
		}
		var receipt *rtorrent.Receipt
		if receipt, err = c.rpc.AddFileStartedWithReceipt(ctx, verified.Bytes, verified.Hash, root, attempt); err == nil {
			hash = receipt.Hash
		}
	}
	switch {
	case errors.Is(err, rtorrent.ErrUnconfirmed):
		return "", err
	case errors.Is(err, rtorrent.ErrExists), errors.Is(err, rtorrent.ErrConfig), errors.Is(err, metainfo.ErrInvalid):
		// An existing torrent belongs to someone else (see Transmission).
		return "", qbittorrent.ErrRejected
	case err != nil:
		return "", err
	}
	return hash, nil
}

func (c rtorrentDownloader) List(ctx context.Context, category, hash string) ([]qbittorrent.Torrent, error) {
	hashes := []string{hash}
	if hash == "" {
		// Only an unresolved submission lists every torrent.
		var err error
		if hashes, err = c.rpc.Hashes(ctx); err != nil {
			return nil, err
		}
	}
	now := time.Now()
	torrents := make([]qbittorrent.Torrent, 0, len(hashes))
	for _, item := range hashes {
		status, err := c.rpc.Status(ctx, item)
		if errors.Is(err, rtorrent.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		torrents = append(torrents, RTorrentSnapshot(status, category, now))
	}
	return torrents, nil
}

// FreeSpace reads d.free_diskspace from a torrent in the managed category
// directory, as rTorrent has no daemon-wide getter. With no such torrent the
// caller measures the download root itself.
func (c rtorrentDownloader) FreeSpace(ctx context.Context) (qbittorrent.Space, error) {
	dir, free, err := c.rpc.FreeSpace(ctx, c.paths.ToRemote(filepath.Join(c.root, "bonnyread")))
	if errors.Is(err, rtorrent.ErrNotFound) {
		return qbittorrent.Space{}, ErrRTorrentFreeSpace
	}
	if err != nil {
		return qbittorrent.Space{}, err
	}
	return qbittorrent.Space{DefaultSavePath: dir, Available: &free}, nil
}

// Remove erases the torrent. rTorrent never deletes payload data, so data is
// deleted here, only inside this client's managed category directory.
func (c rtorrentDownloader) Remove(ctx context.Context, hash string, deleteData bool) error {
	status, err := c.rpc.Status(ctx, hash)
	if errors.Is(err, rtorrent.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := c.rpc.Erase(ctx, hash); err != nil {
		return err
	}
	if !deleteData {
		return nil
	}
	content := filepath.Clean(filepath.FromSlash(c.paths.ToLocal(RTorrentSnapshot(status, qbittorrent.Category, time.Now()).ContentPath)))
	managed := filepath.Join(c.root, qbittorrent.Category)
	if c.root == "" || !filepath.IsAbs(content) || !pathmap.Within(managed, content) || content == managed {
		return nil
	}
	if err := os.RemoveAll(content); err != nil {
		return err
	}
	// Remove the Download's directory too once it is empty.
	if parent := filepath.Dir(content); parent != managed && pathmap.Within(managed, parent) {
		_ = os.Remove(parent)
	}
	return nil
}

// Stop stops one torrent (DLD-057 stop action).
func (c rtorrentDownloader) Stop(ctx context.Context, hash string) error {
	return c.rpc.Stop(ctx, hash)
}

// Reannounce announces one torrent again (DLD-102).
func (c rtorrentDownloader) Reannounce(ctx context.Context, hash string) error {
	return c.rpc.Reannounce(ctx, hash)
}

// Start starts one torrent again.
func (c rtorrentDownloader) Start(ctx context.Context, hash string) error {
	return c.rpc.Start(ctx, hash)
}

// Files lists one torrent's files for content rules (DLD-064).
func (c rtorrentDownloader) Files(ctx context.Context, hash string) ([]dlclient.File, error) {
	files, err := c.rpc.Files(ctx, hash)
	if err != nil {
		return nil, err
	}
	out := make([]dlclient.File, 0, len(files))
	for _, file := range files {
		out = append(out, dlclient.File{Index: file.Index, Path: file.Path, Size: file.Size})
	}
	return out, nil
}

// SkipFiles stops the download of the given file indexes (DLD-064).
func (c rtorrentDownloader) SkipFiles(ctx context.Context, hash string, indexes []int) error {
	return c.rpc.SkipFiles(ctx, hash, indexes)
}

func RTorrentSnapshot(item rtorrent.Status, category string, now time.Time) qbittorrent.Torrent {
	torrent := qbittorrent.Torrent{
		Hash: item.Hash, Category: category, SavePath: item.SavePath, State: rtorrentState(item),
		Ratio: item.Ratio, Downloaded: item.CompletedBytes, Size: item.SizeBytes, Seeds: item.Seeds, Leechers: item.Peers,
		DownRate: item.DownRate, UpRate: item.UpRate, Tracker: RTorrentTracker(item.Message),
	}
	if !item.Meta && !item.Complete && item.LeftBytes > 0 {
		torrent.ETA = rtorrentETA(item.LeftBytes, item.DownRate, torrent.State)
	}
	if !item.Meta {
		progress := 0.0
		if item.SizeBytes > 0 {
			progress = float64(item.CompletedBytes) / float64(item.SizeBytes)
		}
		remaining := item.LeftBytes
		torrent.Progress, torrent.Remaining = &progress, &remaining
		// Before the metadata arrives a magnet always reports "not private".
		private := item.Private
		torrent.Private = &private
		if item.Name != "" && item.Name != "." && item.Name != ".." && path.Base(item.Name) == item.Name {
			torrent.ContentPath = path.Join(item.SavePath, item.Name)
		}
	}
	if !item.FinishedAt.IsZero() && now.After(item.FinishedAt) {
		torrent.SeedingTime = int64(now.Sub(item.FinishedAt) / time.Second)
	}
	return torrent
}

// rtorrentETA estimates the seconds left, as rTorrent reports no ETA. A
// downloading torrent with no transfer has an unbounded one (DLD-021).
func rtorrentETA(left, rate int64, state string) int64 {
	switch {
	case rate > 0:
		return min((left-1)/rate+1, qbittorrent.InfiniteETA)
	case state == "downloading":
		return qbittorrent.InfiniteETA
	}
	return 0
}

// RTorrentTracker classifies the tracker form of d.message (DLD-005). Other
// messages are about storage or hashing, and an empty one is no proof that an
// announce succeeded, so both leave the status unknown.
func RTorrentTracker(message string) string {
	failure, ok := strings.CutPrefix(message, "Tracker: [")
	if !ok {
		return ""
	}
	return string(tracker.Classify(strings.TrimSuffix(failure, "]")))
}

// rtorrentState maps rTorrent flags to the qBittorrent vocabulary of the
// lifecycle. d.message is often a temporary tracker warning; only a failed
// hash check is a client error. The no-progress clock covers the rest.
func rtorrentState(item rtorrent.Status) string {
	switch {
	case item.HashFailed:
		return "error"
	case item.Checking:
		if item.Complete {
			return "checkingUP"
		}
		return "checkingDL"
	case item.Meta:
		if item.Started && item.Active {
			return "metaDL"
		}
		return "stoppedDL"
	case !item.Started || !item.Active:
		if item.Complete {
			return "stoppedUP"
		}
		return "stoppedDL"
	case item.Complete:
		return "uploading"
	}
	return "downloading"
}
