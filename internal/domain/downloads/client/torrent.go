package client

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/payload"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/tracker"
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

// TorrentCapabilitySource exposes the optional interfaces hidden by a
// transport decorator. Decorators can delegate here when those operations
// need no translation. File paths in Files are relative to the torrent.
type TorrentCapabilitySource interface {
	TorrentCapabilities() TorrentTransport
}

// Optional transport capabilities. A transport that implements one lets the
// adapter offer the matching Client capability (DLD-017); Caps reflects
// exactly what the transport implements.
type (
	// TorrentStopper stops and starts one torrent.
	TorrentStopper interface {
		Stop(ctx context.Context, hash string) error
		Start(ctx context.Context, hash string) error
	}
	// TorrentTagger adds and removes cosmetic tags on one torrent without
	// touching its category (DLD-022).
	TorrentTagger interface {
		AddTags(ctx context.Context, hash string, tags []string) error
		RemoveTags(ctx context.Context, hash string, tags []string) error
	}
	// TorrentReannouncer asks the client to announce one torrent to its
	// trackers now (DLD-102).
	TorrentReannouncer interface {
		Reannounce(ctx context.Context, hash string) error
	}
	// TorrentConnectivity reports the torrent daemon's outbound connection state.
	TorrentConnectivity interface {
		TorrentDisconnected(context.Context) (bool, error)
	}
	// TorrentFileSelector lists one torrent's files and skips file indexes.
	// Files of a magnet still fetching metadata is an empty list.
	TorrentFileSelector interface {
		Files(ctx context.Context, hash string) ([]File, error)
		SkipFiles(ctx context.Context, hash string, indexes []int) error
	}
)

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
	_ Stopper       = TorrentAdapter{}
	_ Labeler       = TorrentAdapter{}
	_ FileSelector  = TorrentAdapter{}
	_ Reannouncer   = TorrentAdapter{}
)

// SavePath is the local save path of a Download's payload.
func (a TorrentAdapter) SavePath(marker string) string {
	return filepath.Join(a.Root, a.Category, marker)
}

func (a TorrentAdapter) capabilitySource() TorrentTransport {
	if source, ok := a.Transport.(TorrentCapabilitySource); ok {
		return source.TorrentCapabilities()
	}
	return a.Transport
}

// Connectivity returns the optional daemon connectivity reporter.
func (a TorrentAdapter) Connectivity() (TorrentConnectivity, bool) {
	status, ok := a.capabilitySource().(TorrentConnectivity)
	return status, ok
}

func (a TorrentAdapter) Caps() Caps {
	if a.Kind == Blackhole {
		// No progress, no labels and no removal (DLD-030).
		return Caps{Protocol: Torrent, Labels: LabelNone, Marker: MarkerFileName, Push: PushNone}
	}
	// Every torrent translator reports rates, ETA, last activity and a
	// classified tracker status for a single-torrent listing.
	caps := Caps{Protocol: Torrent, Marker: MarkerInfoHash, Progress: true, SwarmCounts: true, Push: PushNone,
		Rates: true, TrackerStatus: true, LastActivity: true}
	switch a.Kind {
	case QBittorrent, Transmission:
		// qBittorrent reports privacy from 5.0; older versions leave it unknown.
		caps.Labels, caps.ReportsPrivate = LabelCategory, true
	case Deluge, RTorrent:
		// Neither has a category: the managed directory groups the items.
		caps.Labels, caps.ReportsPrivate = LabelDirectory, true
	}
	transport := a.capabilitySource()
	if _, ok := transport.(TorrentTagger); ok {
		// Category or directory still scopes the listing; tags are cosmetic.
		caps.Labels = LabelTags
	}
	_, caps.Stop = transport.(TorrentStopper)
	_, caps.FileSelection = transport.(TorrentFileSelector)
	_, caps.Reannounce = transport.(TorrentReannouncer)
	return caps
}

// Reannounce announces one torrent to its trackers again (DLD-102).
func (a TorrentAdapter) Reannounce(ctx context.Context, ref ClientRef) error {
	reannouncer, ok := a.capabilitySource().(TorrentReannouncer)
	if !ok || a.Kind == Blackhole {
		return ErrUnsupported
	}
	return reannouncer.Reannounce(ctx, string(ref))
}

// Stop stops one torrent (DLD-057 stop action).
func (a TorrentAdapter) Stop(ctx context.Context, ref ClientRef) error {
	stopper, ok := a.capabilitySource().(TorrentStopper)
	if !ok || a.Kind == Blackhole {
		return ErrUnsupported
	}
	return stopper.Stop(ctx, string(ref))
}

// Start starts one torrent again.
func (a TorrentAdapter) Start(ctx context.Context, ref ClientRef) error {
	stopper, ok := a.capabilitySource().(TorrentStopper)
	if !ok || a.Kind == Blackhole {
		return ErrUnsupported
	}
	return stopper.Start(ctx, string(ref))
}

// AddLabels mirrors cosmetic lifecycle labels as tags (DLD-022).
func (a TorrentAdapter) AddLabels(ctx context.Context, ref ClientRef, labels []string) error {
	tagger, ok := a.capabilitySource().(TorrentTagger)
	if !ok || a.Kind == Blackhole {
		return ErrUnsupported
	}
	return tagger.AddTags(ctx, string(ref), labels)
}

// RemoveLabels removes cosmetic tags.
func (a TorrentAdapter) RemoveLabels(ctx context.Context, ref ClientRef, labels []string) error {
	tagger, ok := a.capabilitySource().(TorrentTagger)
	if !ok || a.Kind == Blackhole {
		return ErrUnsupported
	}
	return tagger.RemoveTags(ctx, string(ref), labels)
}

// Files lists one torrent's files; a magnet without metadata has none.
func (a TorrentAdapter) Files(ctx context.Context, ref ClientRef) ([]File, error) {
	selector, ok := a.capabilitySource().(TorrentFileSelector)
	if !ok || a.Kind == Blackhole {
		return nil, ErrUnsupported
	}
	return selector.Files(ctx, string(ref))
}

// SkipFiles stops one torrent from downloading the given file indexes.
func (a TorrentAdapter) SkipFiles(ctx context.Context, ref ClientRef, indexes []int) error {
	selector, ok := a.capabilitySource().(TorrentFileSelector)
	if !ok || a.Kind == Blackhole {
		return ErrUnsupported
	}
	return selector.SkipFiles(ctx, string(ref), indexes)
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
	category := a.Category
	if scope.Kind == ScopeAll {
		// Every item the client reports, whatever its category (DLD-106).
		category = ""
	}
	torrents, err := a.Transport.List(ctx, category, string(ref))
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
		DownRate: max(t.DownRate, 0), UpRate: max(t.UpRate, 0), ETA: time.Duration(max(t.ETA, 0)) * time.Second,
		Seeders: t.Seeds, Leechers: t.Leechers, Ratio: t.Ratio,
		SeedingTime: time.Duration(t.SeedingTime) * time.Second, Private: t.Private,
		Tracker: trackerStatus(t.Tracker), SavePath: t.SavePath, OutputPath: t.ContentPath,
	}
	if t.LastActivity > 0 {
		observed.LastActivity = time.Unix(t.LastActivity, 0).UTC()
	}
	if state == StateFailed {
		observed.FailReason = FailOther
	}
	return observed
}

// trackerStatus maps the transport's classified tracker status.
func trackerStatus(status string) TrackerStatus {
	switch tracker.Status(status) {
	case tracker.OK:
		return TrackerOK
	case tracker.Unregistered:
		return TrackerUnregistered
	case tracker.Down:
		return TrackerDown
	default:
		return TrackerUnknown
	}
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
