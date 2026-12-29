package client

import "time"

// State is the normalised client state of an item (DLD-021).
type State string

const (
	StateQueued      State = "queued"
	StateMetadata    State = "metadata"
	StateDownloading State = "downloading"
	StatePaused      State = "paused"
	StateChecking    State = "checking"
	StateCompleted   State = "completed"
	StateSeeding     State = "seeding"
	StateStopped     State = "stopped"
	StateFailed      State = "failed"
	StateWarning     State = "warning"
)

// StateDetail qualifies State with a typed reason.
type StateDetail string

const (
	DetailNone         StateDetail = ""
	DetailMissingFiles StateDetail = "missing_files"
	DetailClientError  StateDetail = "client_error"
	DetailDHTDisabled  StateDetail = "dht_disabled"
	DetailUnknownState StateDetail = "unknown_state"
)

// TrackerStatus is the shared tracker classification (DLD-005).
type TrackerStatus string

const (
	TrackerUnknown      TrackerStatus = "unknown"
	TrackerOK           TrackerStatus = "ok"
	TrackerUnregistered TrackerStatus = "unregistered"
	TrackerDown         TrackerStatus = "down"
)

// FailReason is why a client reports an item as failed.
type FailReason string

const (
	FailNone              FailReason = ""
	FailRepair            FailReason = "usenet_repair_failed"
	FailUnpack            FailReason = "usenet_unpack_failed"
	FailMissingArticles   FailReason = "usenet_missing_articles"
	FailEncrypted         FailReason = "encrypted"
	FailDuplicateRejected FailReason = "duplicate_rejected"
	FailDiskFull          FailReason = "disk_full"
	FailOther             FailReason = "other"
)

// File is one file of a client item.
type File struct {
	Index int
	Path  string
	Size  int64
}

// Observation is the normalised latest state of one client item (DLD-021).
// Fields a client cannot report keep their zero value; Caps says which ones
// are meaningful.
type Observation struct {
	Ref ClientRef
	// Marker is the Download id the item carries, or "" for an item bonnyread
	// did not add (DLD-034, DLD-037).
	Marker   string
	Category string
	State    State
	Detail   StateDetail
	// ClientState is the client's raw state name, kept for display and the
	// stored observation only; nothing may branch on it (DLD-004).
	ClientState string
	// Done is the adapter's settled-completion verdict (DLD-036): the payload
	// is fully on disk and not being checked or moved.
	Done bool

	Downloaded, Total, Wanted int64
	Progress                  *float64
	DownRate, UpRate          int64
	ETA                       time.Duration
	Seeders, Leechers         int64
	Ratio                     float64
	SeedingTime               time.Duration
	LastActivity              time.Time
	Private                   *bool
	Tracker                   TrackerStatus
	// SavePath and OutputPath are local, after path mapping (DLD-024).
	SavePath   string
	OutputPath string
	Files      []File
	FailReason FailReason
	// AltSpeedActive reports the client's alternative speed limit.
	AltSpeedActive bool

	// Settlement is set by adapters whose clients settle completion through
	// their own history (NZBFast, D21). It carries the adapter's typed verdict.
	Settlement *Settlement
}

// Settlement is an adapter's typed completion verdict for clients that keep
// an authoritative history (DLD-036). Phase and Detail are Download phase and
// detail codes; HeldRef names a held duplicate (DLD-014).
type Settlement struct {
	Phase   string
	Detail  string
	HeldRef ClientRef
}

// Active reports whether a downloading item is trying to transfer, so that
// its no-progress clock runs (DLD-051). Paused, queued and checking items
// freeze the clock.
func (o Observation) Active() bool {
	return o.State == StateDownloading || o.State == StateMetadata
}

// Managed reports whether the item carries a bonnyread marker.
func (o Observation) Managed() bool { return o.Marker != "" }

// Match finds the single item for a Download. An item matches by marker and,
// when ref is known, by client reference too (DLD-034). ambiguous is true when
// several items match; then nothing is returned.
func (s Snapshot) Match(ref ClientRef, marker string) (match *Observation, ambiguous bool) {
	for i := range s.Items {
		item := &s.Items[i]
		if item.Marker != marker || (ref != "" && item.Ref != ref) {
			continue
		}
		if match != nil {
			return nil, true
		}
		match = item
	}
	return match, false
}

// Unmanaged returns the items in bonnyread's category that carry no marker
// (DLD-037). Policies, seeding and housekeeping ignore them.
func (s Snapshot) Unmanaged(category string) []Observation {
	var out []Observation
	for _, item := range s.Items {
		if item.Marker == "" && item.Category == category {
			out = append(out, item)
		}
	}
	return out
}

// collapseFloor is the smallest previous complete listing whose drop to zero
// items marks a new listing as collapsed.
const collapseFloor = 3

// Collapsed reports whether a category listing looks collapsed (DLD-020):
// zero items where the previous complete snapshot had several. An adapter
// sets Snapshot.Complete=false when it does.
func Collapsed(previous, current int) bool {
	return current == 0 && previous >= collapseFloor
}

// PollBands are a client's adaptive poll intervals (DLD-035).
type PollBands struct {
	Fast, Slow, SeedingOnly time.Duration
}

// DefaultPollBands are the DLD-035 defaults.
var DefaultPollBands = PollBands{Fast: 5 * time.Second, Slow: time.Minute, SeedingOnly: 5 * time.Minute}

// PollLoad is what a client currently holds for bonnyread.
type PollLoad struct {
	// Active counts Downloads in submitting, downloading or extracting.
	Active int
	// Seeding counts payloads past downloading that the client still holds.
	Seeding int
	// Other counts any other managed item, such as an import waiting on the
	// user.
	Other int
	// Subscribed is true while a UI watches the queue.
	Subscribed bool
}

// PollInterval picks the band (DLD-035): fast while anything is active or a
// UI is subscribed, seeding-only when the client holds only seeding items,
// slow otherwise.
func PollInterval(bands PollBands, load PollLoad) time.Duration {
	switch {
	case load.Active > 0 || load.Subscribed:
		return bands.Fast
	case load.Seeding > 0 && load.Other == 0:
		return bands.SeedingOnly
	default:
		return bands.Slow
	}
}
