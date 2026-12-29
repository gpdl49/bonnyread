// Package client is the download-client abstraction of 05-downloads §3
// (DLD-017–DLD-023): the core Client interface every adapter implements, its
// declared capabilities, the normalised Snapshot and Observation an adapter
// produces from a client listing, and client selection.
//
// Adapters live next to their transports: Torrent wraps every
// qBittorrent-shaped transport (qBittorrent and Qui, Transmission, Deluge,
// rTorrent), and the app wraps NZBFast and the torrent blackhole. Components
// outside adapters work only with these types; they never branch on text a
// client supplied (DLD-004).
package client

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/payload"
)

// Client is the core adapter interface (DLD-017).
type Client interface {
	Caps() Caps
	// Add is idempotent on req.Marker.
	Add(ctx context.Context, req AddRequest) (ClientRef, error)
	List(ctx context.Context, scope ListScope) (Snapshot, error)
	// Remove treats "not found" as success.
	Remove(ctx context.Context, ref ClientRef, deleteData bool) error
	Health(ctx context.Context) error
}

// Optional capabilities (DLD-017). Callers discover them by type assertion
// and must also check the matching Caps flag.
type (
	// FileSelector lists a client item's files and skips file indexes.
	FileSelector interface {
		Files(ctx context.Context, ref ClientRef) ([]File, error)
		SkipFiles(ctx context.Context, ref ClientRef, indexes []int) error
	}
	// Labeler adds and removes cosmetic lifecycle labels (DLD-022).
	Labeler interface {
		AddLabels(ctx context.Context, ref ClientRef, labels []string) error
		RemoveLabels(ctx context.Context, ref ClientRef, labels []string) error
	}
	// Stopper stops and starts a client item.
	Stopper interface {
		Stop(ctx context.Context, ref ClientRef) error
		Start(ctx context.Context, ref ClientRef) error
	}
	// Reannouncer asks the client to announce to its trackers again.
	Reannouncer interface {
		Reannounce(ctx context.Context, ref ClientRef) error
	}
	// GlobPusher pushes excluded-file globs to the client.
	GlobPusher interface {
		PushGlobs(ctx context.Context, globs []string) error
	}
	// SeedLimitSetter sets per-item seed limits.
	SeedLimitSetter interface {
		SetSeedLimits(ctx context.Context, ref ClientRef, ratio float64, seconds int64) error
	}
	// SpaceReporter reports the client's free space at its default save path.
	// It is not a DLD-017 capability; evaluation's free-space gate uses it.
	SpaceReporter interface {
		FreeSpace(ctx context.Context) (Space, error)
	}
)

// Space is a client's default save path and the free bytes there, if known.
type Space struct {
	SavePath  string
	Available *int64
}

// Protocol is the transfer protocol a client handles.
type Protocol string

const (
	Torrent Protocol = "torrent"
	Usenet  Protocol = "usenet"
	DDL     Protocol = "ddl"
)

// LabelKind is how a client groups items.
type LabelKind string

const (
	LabelNone      LabelKind = "none"
	LabelCategory  LabelKind = "category"
	LabelTags      LabelKind = "tags"
	LabelDirectory LabelKind = "directory"
)

// MarkerKind is what identifies a client item as a Download's (DLD-034).
type MarkerKind string

const (
	MarkerInfoHash MarkerKind = "info_hash"
	MarkerNZBName  MarkerKind = "nzb_name"
	MarkerFileName MarkerKind = "file_name"
	MarkerJobID    MarkerKind = "job_id"
)

// PushKind is how a client can hint bonnyread to poll (DLD-007).
type PushKind string

const (
	PushNone           PushKind = "none"
	PushCompletionHook PushKind = "completion_hook"
)

// Caps declares what a client supports (DLD-018). Policies and actions that
// need a capability the client lacks are skipped for it.
type Caps struct {
	Protocol          Protocol
	Labels            LabelKind
	FileSelection     bool
	FileListAtAdd     bool
	TrackerStatus     bool
	SwarmCounts       bool
	LastActivity      bool
	AltSpeedProbe     bool
	PerItemSeedLimits bool
	ExcludedGlobs     bool
	ReportsPrivate    bool
	Marker            MarkerKind
	// Unpacks means the client repairs and unpacks payloads itself.
	Unpacks bool
	// Progress means the client reports byte progress.
	Progress bool
	// Rates means the client reports DownRate, UpRate and ETA, so that the
	// slow_speed and slow_eta policies can run (DLD-054).
	Rates bool
	// Stop means the adapter implements Stopper for this client.
	Stop bool
	// Reannounce means the adapter implements Reannouncer for this client.
	Reannounce bool
	Push       PushKind
}

// AddRequest is one add (DLD-017, DLD-019). Payload is TorrentFile, Magnet,
// NZB or LinkGroups. SavePath is a local path; the adapter maps it to the
// client's form (DLD-024).
type AddRequest struct {
	Marker   string
	Payload  payload.Payload
	Category string
	SavePath string
}

// ClientRef is the client's own identifier for an item: an info hash, an
// NZBFast nzo_id or a blackhole file name.
type ClientRef string

// ScopeKind selects which client items List returns.
type ScopeKind string

const (
	// ScopeOurs lists items in bonnyread's category or carrying its marker.
	ScopeOurs ScopeKind = "ours"
	// ScopeAll lists every item the client reports.
	ScopeAll ScopeKind = "all"
)

// ListScope narrows a listing. Ref and Marker are optional hints that let an
// adapter list one item cheaply; an adapter may ignore them and list more.
type ListScope struct {
	Kind   ScopeKind
	Ref    ClientRef
	Marker string
}

// Snapshot is one listing (DLD-020). OK is false when the listing failed;
// Complete is false when it may have dropped items, and then no absence-based
// decision (vanished, orphan) may be taken from it.
type Snapshot struct {
	OK       bool
	Complete bool
	At       time.Time
	Items    []Observation
}

// Errors an adapter returns from Add. Only ErrUnavailable and ErrRejected are
// definitive pre-acceptance failures, after which selection may try the next
// client (DLD-023). Every other error is ambiguous (DLD-014).
var (
	// ErrUnavailable means the client could not be reached and did not
	// receive the add.
	ErrUnavailable = errors.New("download client unavailable")
	// ErrRejected means the client refused the add.
	ErrRejected = errors.New("download client rejected the add")
	// ErrUnsupported means the adapter does not support the operation.
	ErrUnsupported = errors.New("download client operation unsupported")
)

// Definitive reports whether an Add error proves the client did not accept
// the item.
func Definitive(err error) bool {
	return errors.Is(err, ErrUnavailable) || errors.Is(err, ErrRejected)
}
