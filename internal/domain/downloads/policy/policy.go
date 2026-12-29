// Package policy is the download policy engine of 05-downloads.md §8 and §9:
// the condition clocks (DLD-051), the DownloadPolicy scope match and
// per-condition selection (DLD-056), the actions (DLD-057), the default
// policy set (DLD-059), simulate mode (DLD-060) and the file-content policy
// checkpoints (DLD-062–DLD-066).
//
// It is a pure function over (download, observation, clocks, policies, now)
// producing new clocks and actions (00-overview "Download policy"). It has
// no storage or client side effects; the caller persists the clocks and
// performs the actions in the poll job's fenced transaction.
package policy

import (
	"slices"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
)

// Condition is a DownloadPolicy condition (DLD-054).
type Condition string

const (
	NoProgress    Condition = "no_progress"
	Metadata      Condition = "metadata"
	SlowSpeed     Condition = "slow_speed"
	SlowETA       Condition = "slow_eta"
	Unregistered  Condition = "unregistered"
	NoSeeders     Condition = "no_seeders"
	MaxAge        Condition = "max_age"
	ImportBlocked Condition = "import_blocked"
	ExtractFailed Condition = "extract_failed"
)

// Conditions lists every condition in evaluation order.
var Conditions = []Condition{NoProgress, Metadata, SlowSpeed, SlowETA, Unregistered, NoSeeders, MaxAge, ImportBlocked, ExtractFailed}

// Action is a DownloadPolicy action (DLD-057).
type Action string

const (
	Fail    Action = "fail"
	Notify  Action = "notify"
	Stop    Action = "stop"
	Relabel Action = "relabel"
)

// Actions lists every action.
var Actions = []Action{Fail, Notify, Stop, Relabel}

// Privacy is a scope's privacy filter.
type Privacy string

const (
	PrivacyAny     Privacy = "any"
	PrivacyPublic  Privacy = "public"
	PrivacyPrivate Privacy = "private"
)

// Disposition is what the failure handler does with the client item
// (DLD-089 step 3).
type Disposition string

const (
	DispositionDefault    Disposition = ""
	DispositionKeep       Disposition = "keep"
	DispositionStop       Disposition = "stop"
	DispositionRemove     Disposition = "remove"
	DispositionRemoveData Disposition = "remove_data"
)

// Scope selects the downloads a policy applies to (DLD-056). Empty lists
// match everything.
type Scope struct {
	Protocols  []dlclient.Protocol `json:"protocols,omitempty"`
	Privacy    Privacy             `json:"privacy,omitempty"`
	IndexerIDs []string            `json:"indexerIds,omitempty"`
	ClientIDs  []string            `json:"clientIds,omitempty"`
	Tags       []string            `json:"tags,omitempty"`
	MediaKinds []string            `json:"mediaKinds,omitempty"`
	// CompletionMin and CompletionMax bound completion in percent as
	// (min, max]. Nil is unbounded.
	CompletionMin *float64 `json:"completionMin,omitempty"`
	CompletionMax *float64 `json:"completionMax,omitempty"`
	MinSize       *int64   `json:"minSize,omitempty"`
	MaxSize       *int64   `json:"maxSize,omitempty"`
	// Blackhole restricts a policy to blackhole clients (DLD-054 max_age).
	Blackhole bool `json:"blackhole,omitempty"`
}

// Params are a condition's parameters (DLD-054).
type Params struct {
	MinProgressBytes   int64  `json:"minProgressBytes,omitempty"`
	MinSpeed           int64  `json:"minSpeed,omitempty"` // bytes per second
	WindowSeconds      int64  `json:"windowSeconds,omitempty"`
	MaxETA             int64  `json:"maxEta,omitempty"` // seconds
	IgnoreWhenAltSpeed bool   `json:"ignoreWhenAltSpeed,omitempty"`
	ReasonClass        string `json:"reasonClass,omitempty"`
}

// ActionParams parameterise an action (DLD-057).
type ActionParams struct {
	Blocklist         bool        `json:"blocklist,omitempty"`
	Search            bool        `json:"search,omitempty"`
	ClientDisposition Disposition `json:"clientDisposition,omitempty"`
	Label             string      `json:"label,omitempty"`
}

// Policy is one DownloadPolicy row.
type Policy struct {
	ID           string
	Name         string
	Enabled      bool
	Priority     int
	Condition    Condition
	Scope        Scope
	AfterSeconds int64
	Params       Params
	Action       Action
	ActionParams ActionParams
	Simulate     bool
}

// Download is what the evaluator needs to know about one download.
type Download struct {
	Protocol dlclient.Protocol
	// Private is nil while privacy is unknown; unknown counts as private
	// for scope matching, so the longer threshold applies.
	Private   *bool
	IndexerID string
	ClientID  string
	Blackhole bool
	Tags      []string
	MediaKind string
	Size      int64
	// Rates is true when the client reports download rate and ETA; the
	// slow_speed and slow_eta conditions need them.
	Rates bool
}

// Public reports known public privacy.
func (d Download) Public() bool { return d.Private != nil && !*d.Private }

// Matches reports whether a policy's scope covers a download at a
// completion percentage (DLD-056).
func (s Scope) Matches(d Download, completion float64) bool {
	if len(s.Protocols) > 0 && !slices.Contains(s.Protocols, d.Protocol) {
		return false
	}
	switch s.Privacy {
	case PrivacyPublic:
		if !d.Public() {
			return false
		}
	case PrivacyPrivate:
		if d.Public() {
			return false
		}
	}
	if s.Blackhole && !d.Blackhole {
		return false
	}
	if len(s.IndexerIDs) > 0 && !slices.Contains(s.IndexerIDs, d.IndexerID) {
		return false
	}
	if len(s.ClientIDs) > 0 && !slices.Contains(s.ClientIDs, d.ClientID) {
		return false
	}
	if len(s.MediaKinds) > 0 && !slices.Contains(s.MediaKinds, d.MediaKind) {
		return false
	}
	if len(s.Tags) > 0 && !slices.ContainsFunc(s.Tags, func(tag string) bool { return slices.Contains(d.Tags, tag) }) {
		return false
	}
	if s.CompletionMin != nil && completion <= *s.CompletionMin {
		return false
	}
	if s.CompletionMax != nil && completion > *s.CompletionMax {
		return false
	}
	if s.MinSize != nil && d.Size < *s.MinSize {
		return false
	}
	if s.MaxSize != nil && d.Size > *s.MaxSize {
		return false
	}
	return true
}

// Applies reports whether a condition can be evaluated for a client with
// caps (DLD-018, DLD-054). Policies whose condition needs a capability the
// client lacks are skipped.
func (c Condition) Applies(caps dlclient.Caps, blackhole bool) bool {
	if blackhole {
		return c == MaxAge || c == ImportBlocked || c == ExtractFailed
	}
	switch c {
	case NoProgress:
		return caps.Protocol != dlclient.Usenet || caps.Progress
	case Metadata:
		return caps.Protocol == dlclient.Torrent
	case SlowSpeed, SlowETA:
		return caps.Protocol != dlclient.DDL && (caps.Protocol == dlclient.Torrent || caps.Progress)
	case Unregistered:
		return caps.Protocol == dlclient.Torrent && caps.TrackerStatus
	case NoSeeders:
		return caps.Protocol == dlclient.Torrent && caps.SwarmCounts
	default:
		return true
	}
}

// Selection is the policy chosen per condition for one download.
type Selection map[Condition]Policy

// Select collects the enabled policies whose scope matches and keeps, per
// condition, the one with the highest priority (DLD-056). Ties go to the
// policy listed first. Conditions the client cannot evaluate are dropped.
func Select(policies []Policy, d Download, caps dlclient.Caps, completion float64) Selection {
	out := Selection{}
	for _, p := range policies {
		if !p.Enabled || !p.Condition.Applies(caps, d.Blackhole) || !p.Scope.Matches(d, completion) {
			continue
		}
		if (p.Condition == SlowSpeed || p.Condition == SlowETA) && !d.Rates {
			continue
		}
		if current, ok := out[p.Condition]; ok && current.Priority >= p.Priority {
			continue
		}
		out[p.Condition] = p
	}
	return out
}

// DefaultMinProgress is the progress that resets no_progress when no
// policy in scope names one (DLD-059: 50 MB).
const DefaultMinProgress int64 = 50 << 20

// MinProgress is the smallest min_progress_bytes among the policies in
// scope (DLD-051), or DefaultMinProgress.
func (s Selection) MinProgress() int64 {
	var smallest int64
	for _, p := range s {
		if p.Params.MinProgressBytes > 0 && (smallest == 0 || p.Params.MinProgressBytes < smallest) {
			smallest = p.Params.MinProgressBytes
		}
	}
	if smallest == 0 {
		return DefaultMinProgress
	}
	return smallest
}

// DefaultDisposition is DLD-058: keep private torrents (unknown privacy
// counts as private), remove public torrents and Usenet with their data.
func DefaultDisposition(protocol dlclient.Protocol, private *bool) Disposition {
	if protocol == dlclient.Torrent && (private == nil || *private) {
		return DispositionKeep
	}
	return DispositionRemoveData
}
