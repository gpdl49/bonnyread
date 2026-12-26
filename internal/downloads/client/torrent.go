package client

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/downloads/payload"
	"github.com/gpdl49/bonnyread/internal/downloads/qbittorrent"
)

// TorrentTransport is the qBittorrent-shaped transport every torrent client
// translates to: qBittorrent and Qui natively, and Transmission, Deluge and
// rTorrent through their translators. Paths are already local (DLD-024).
type TorrentTransport interface {
	Version(context.Context) (string, error)
	EnsureCategory(context.Context, string) error
	// Add returns the info hash when the client reports it.
	Add(context.Context, qbittorrent.AddRequest) (string, error)
	List(ctx context.Context, category, hash string) ([]qbittorrent.Torrent, error)
	FreeSpace(context.Context) (qbittorrent.Space, error)
	Remove(ctx context.Context, hash string, deleteData bool) error
}

// TorrentKind names a torrent transport.
type TorrentKind string

const (
	QBittorrent  TorrentKind = "qbittorrent"
	Transmission TorrentKind = "transmission"
	Deluge       TorrentKind = "deluge"
	RTorrent     TorrentKind = "rtorrent"
	// Blackhole is the in-process torrent blackhole (DLD-030). Its transport
	// only checks health: submission publishes through the fenced spool and
	// completion is read from the completed folder.
	Blackhole TorrentKind = "blackhole"
)

// TorrentAdapter is the Client of every qBittorrent-shaped transport. Each
// Download's payload is saved under Root/Category/<marker>, so the marker is
// read back from the save path and never from the torrent name (DLD-034).
type TorrentAdapter struct {
	Transport TorrentTransport
	Kind      TorrentKind
	// Root is the local download root; Category is bonnyread's category.
	Root     string
	Category string
}

var (
	_ Client        = TorrentAdapter{}
	_ SpaceReporter = TorrentAdapter{}
)

// SavePath is the local save path of a Download's payload.
func (a TorrentAdapter) SavePath(marker string) string {
	return filepath.Join(a.Root, a.Category, marker)
}

func (a TorrentAdapter) Caps() Caps {
	caps := Caps{Protocol: Torrent, Marker: MarkerInfoHash, Progress: true, SwarmCounts: true, Push: PushNone}
	switch a.Kind {
	case QBittorrent:
		// qBittorrent reports privacy from 5.0; older versions leave it unknown.
		caps.Labels, caps.ReportsPrivate = LabelCategory, true
	case Transmission:
		caps.Labels, caps.ReportsPrivate = LabelCategory, true
	case Blackhole:
		// No progress, no labels and no removal (DLD-030).
		return Caps{Protocol: Torrent, Labels: LabelNone, Marker: MarkerFileName, Push: PushNone}
	case Deluge, RTorrent:
		// Neither has a category: the managed directory groups the items.
		caps.Labels, caps.ReportsPrivate = LabelDirectory, true
	}
	return caps
}

// Prepare ensures bonnyread's category exists.
func (a TorrentAdapter) Prepare(ctx context.Context) error {
	return a.Transport.EnsureCategory(ctx, a.Category)
}

func (a TorrentAdapter) Add(ctx context.Context, req AddRequest) (ClientRef, error) {
	category, save := req.Category, req.SavePath
	if category == "" {
		category = a.Category
	}
	if save == "" {
		save = a.SavePath(req.Marker)
	}
	input := qbittorrent.AddRequest{Category: category, SavePath: save}
	switch p := req.Payload.(type) {
	case payload.Magnet:
		input.URL = p.URI.Reveal()
	case payload.TorrentFile:
		input.File = p.Metainfo.Bytes()
	default:
		// Only torrent payloads reach a torrent client.
		return "", ErrRejected
	}
	hash, err := a.Transport.Add(ctx, input)
	if errors.Is(err, qbittorrent.ErrRejected) || errors.Is(err, qbittorrent.ErrConfig) {
		return "", errors.Join(ErrRejected, err)
	}
	return ClientRef(hash), err
}

func (a TorrentAdapter) List(ctx context.Context, scope ListScope) (Snapshot, error) {
	ref := scope.Ref
	torrents, err := a.Transport.List(ctx, a.Category, string(ref))
	if err != nil {
		return Snapshot{}, err
	}
	snapshot := Snapshot{OK: true, Complete: true, At: time.Now(), Items: make([]Observation, 0, len(torrents))}
	for _, t := range torrents {
		snapshot.Items = append(snapshot.Items, a.observe(t))
	}
	return snapshot, nil
}

func (a TorrentAdapter) Remove(ctx context.Context, ref ClientRef, deleteData bool) error {
	return a.Transport.Remove(ctx, string(ref), deleteData)
}

func (a TorrentAdapter) Health(ctx context.Context) error {
	_, err := a.Transport.Version(ctx)
	return err
}

// Version reports the client version for the settings test.
func (a TorrentAdapter) Version(ctx context.Context) (string, error) {
	return a.Transport.Version(ctx)
}

func (a TorrentAdapter) FreeSpace(ctx context.Context) (Space, error) {
	space, err := a.Transport.FreeSpace(ctx)
	return Space{SavePath: space.DefaultSavePath, Available: space.Available}, err
}

// marker returns the Download id of a torrent saved under the managed
// category directory, or "" for any other torrent.
func (a TorrentAdapter) marker(t qbittorrent.Torrent) string {
	if t.Category != a.Category || t.SavePath == "" {
		return ""
	}
	save := filepath.Clean(t.SavePath)
	if filepath.Dir(save) != filepath.Join(a.Root, a.Category) {
		return ""
	}
	// Every marker is a Download UUID; another directory name there is not
	// bonnyread's (DLD-037).
	if _, err := uuid.Parse(filepath.Base(save)); err != nil {
		return ""
	}
	return filepath.Base(save)
}

func (a TorrentAdapter) observe(t qbittorrent.Torrent) Observation {
	state, detail := TorrentState(t)
	observed := Observation{
		Ref: ClientRef(t.Hash), Marker: a.marker(t), Category: t.Category,
		State: state, Detail: detail, ClientState: t.State, Done: t.Status() == qbittorrent.Complete,
		Downloaded: t.Downloaded, Total: t.Size, Wanted: t.Size, Progress: t.Progress,
		Seeders: t.Seeds, Leechers: t.Leechers, Ratio: t.Ratio,
		SeedingTime: time.Duration(t.SeedingTime) * time.Second, Private: t.Private,
		Tracker: TrackerUnknown, SavePath: t.SavePath, OutputPath: t.ContentPath,
	}
	if state == StateFailed {
		observed.FailReason = FailOther
	}
	return observed
}

// TorrentState normalises a qBittorrent state name, which every torrent
// translator emits, to State (DLD-021).
func TorrentState(t qbittorrent.Torrent) (State, StateDetail) {
	complete := t.Status() == qbittorrent.Complete
	switch t.State {
	case "downloading", "forcedDL", "stalledDL":
		return StateDownloading, DetailNone
	case "metaDL", "forcedMetaDL":
		return StateMetadata, DetailNone
	case "queuedDL":
		return StateQueued, DetailNone
	case "pausedDL", "stoppedDL":
		return StatePaused, DetailNone
	case "checkingUP", "checkingDL", "checkingResumeData", "moving", "allocating":
		return StateChecking, DetailNone
	case "error":
		return StateFailed, DetailClientError
	case "missingFiles":
		return StateFailed, DetailMissingFiles
	case "uploading", "forcedUP", "stalledUP":
		if complete {
			return StateSeeding, DetailNone
		}
	case "queuedUP":
		if complete {
			return StateCompleted, DetailNone
		}
	case "pausedUP", "stoppedUP":
		if complete {
			return StateStopped, DetailNone
		}
	}
	// An upload state without a settled payload, or a state this version
	// does not know, is a warning that neither imports nor runs the clock.
	return StateWarning, DetailUnknownState
}

// ProblemCode is the Download detail code of a failed client state.
func ProblemCode(detail StateDetail) string {
	switch detail {
	case DetailClientError:
		return "torrent_error"
	case DetailMissingFiles:
		return "missing_files"
	}
	return ""
}
