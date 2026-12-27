// Package processing implements the external processing hold (05-downloads
// §11, D20, DLD-075–DLD-081): rule matching, the bonnyread-owned working
// directory, callback resolution and the timeout and failure decisions.
//
// The package is pure apart from the working-directory copy; the app owns
// the Download transitions, events and jobs.
package processing

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
)

// DefaultTimeout is the hold timeout when a rule sets none (DLD-080, OPN-108).
const DefaultTimeout = 6 * time.Hour

// OnTimeout is what happens when a hold is not resolved in time (DLD-080).
type OnTimeout string

const (
	TimeoutImportBlocked     OnTimeout = "import_blocked"
	TimeoutFail              OnTimeout = "fail"
	TimeoutImportUnprocessed OnTimeout = "import_unprocessed"
)

// OnFailed is what happens when a held file is marked failed (DLD-079).
type OnFailed string

const (
	FailedImportBlocked OnFailed = "import_blocked"
	FailedFail          OnFailed = "fail"
)

// Typed details for the processing outcomes (DLD-079, DLD-080).
const (
	DetailRequested   = "processing_requested"
	DetailFailed      = "processing_failed"
	DetailTimeout     = "processing_timeout"
	DetailReady       = "processing_ready"
	DetailReleased    = "processing_released"
	DetailUnprocessed = "processing_unprocessed"
)

// Scope narrows a rule. An empty list matches everything (DLD-075).
type Scope struct {
	MediaKinds []string `json:"mediaKinds,omitempty"`
	SlotIDs    []string `json:"slotIds,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	IndexerIDs []string `json:"indexerIds,omitempty"`
	ClientIDs  []string `json:"clientIds,omitempty"`
	Protocols  []string `json:"protocols,omitempty"`
}

// Rule is one ProcessingRule (DLD-075).
type Rule struct {
	ID             string
	Name           string
	Enabled        bool
	Priority       int
	Position       int
	Scope          Scope
	TimeoutSeconds int64
	OnTimeout      OnTimeout
	OnFailed       OnFailed
}

// Timeout returns the rule's hold timeout.
func (r Rule) Timeout() time.Duration {
	if r.TimeoutSeconds <= 0 {
		return DefaultTimeout
	}
	return time.Duration(r.TimeoutSeconds) * time.Second
}

// MaxTimeoutSeconds bounds a rule's timeout at 30 days.
const MaxTimeoutSeconds = 30 * 24 * 3600

// Validate checks a rule before it is stored.
func (r Rule) Validate() error {
	switch {
	case strings.TrimSpace(r.Name) == "" || len(r.Name) > 200:
		return errors.New("a processing rule needs a name of at most 200 characters")
	case r.TimeoutSeconds < 60 || r.TimeoutSeconds > MaxTimeoutSeconds:
		return fmt.Errorf("timeoutSeconds must be between 60 and %d", MaxTimeoutSeconds)
	}
	switch r.OnTimeout {
	case TimeoutImportBlocked, TimeoutFail, TimeoutImportUnprocessed:
	default:
		return fmt.Errorf("onTimeout %q is not import_blocked, fail or import_unprocessed", r.OnTimeout)
	}
	switch r.OnFailed {
	case FailedImportBlocked, FailedFail:
	default:
		return fmt.Errorf("onFailed %q is not import_blocked or fail", r.OnFailed)
	}
	for _, kind := range r.Scope.MediaKinds {
		if !slices.Contains([]string{"movie", "tv", "music", "book", "comic"}, kind) {
			return fmt.Errorf("unknown media kind %q", kind)
		}
	}
	for _, protocol := range r.Scope.Protocols {
		if !slices.Contains([]string{"torrent", "usenet", "ddl"}, protocol) {
			return fmt.Errorf("unknown protocol %q", protocol)
		}
	}
	return nil
}

// Subject is what a rule's scope is matched against.
type Subject struct {
	MediaKind string
	SlotIDs   []string
	Tags      []string
	IndexerID string
	ClientID  string
	Protocol  string
}

func (s Scope) matches(subject Subject) bool {
	one := func(list []string, value string) bool { return len(list) == 0 || slices.Contains(list, value) }
	any := func(list, values []string) bool {
		return len(list) == 0 || slices.ContainsFunc(values, func(v string) bool { return slices.Contains(list, v) })
	}
	return one(s.MediaKinds, subject.MediaKind) && any(s.SlotIDs, subject.SlotIDs) && any(s.Tags, subject.Tags) &&
		one(s.IndexerIDs, subject.IndexerID) && one(s.ClientIDs, subject.ClientID) && one(s.Protocols, subject.Protocol)
}

// Match returns the enabled rule with the highest priority whose scope
// matches (DLD-076). Ties go to the earlier position, then the id.
func Match(rules []Rule, subject Subject) (Rule, bool) {
	var best *Rule
	for i := range rules {
		rule := &rules[i]
		if !rule.Enabled || !rule.Scope.matches(subject) {
			continue
		}
		if best == nil || rule.Priority > best.Priority ||
			rule.Priority == best.Priority && (rule.Position < best.Position || rule.Position == best.Position && rule.ID < best.ID) {
			best = rule
		}
	}
	if best == nil {
		return Rule{}, false
	}
	return *best, true
}

// Result is a held file's state.
type Result string

const (
	Pending Result = "pending"
	Ready   Result = "ready"
	Failed  Result = "failed"
)

// File is one held file in the working directory (DLD-078).
type File struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Class  string `json:"class"`
	Result Result `json:"result"`
	Detail string `json:"detail,omitempty"`
}

// FileResult is one per-file callback entry (DLD-079).
type FileResult struct {
	Path   string
	Result Result
	Detail string
}

// Callback is a processing callback: a whole-download result or per-file
// results.
type Callback struct {
	Result Result
	Detail string
	Files  []FileResult
}

// ErrInvalidCallback reports a callback that cannot be applied.
var ErrInvalidCallback = errors.New("invalid processing callback")

func validRelative(name string) bool {
	return name != "" && name != "." && !strings.HasPrefix(name, "/") && path.Clean(name) == name &&
		!strings.HasPrefix(name, "../") && name != ".." && !strings.ContainsRune(name, 0) && !strings.Contains(name, "\\")
}

// Apply records a callback against the held files. Unknown paths name files
// the tool added; they are recorded with their result. A whole-download
// result resolves every pending file.
func Apply(files []File, callback Callback) ([]File, error) {
	out := slices.Clone(files)
	valid := func(r Result) bool { return r == Ready || r == Failed }
	switch {
	case callback.Result != "" && len(callback.Files) > 0:
		return nil, fmt.Errorf("%w: send either result or files", ErrInvalidCallback)
	case callback.Result != "":
		if !valid(callback.Result) {
			return nil, fmt.Errorf("%w: result must be ready or failed", ErrInvalidCallback)
		}
		for i := range out {
			if out[i].Result == Pending {
				out[i].Result, out[i].Detail = callback.Result, callback.Detail
			}
		}
		return out, nil
	case len(callback.Files) == 0:
		return nil, fmt.Errorf("%w: send result or files", ErrInvalidCallback)
	}
	for _, entry := range callback.Files {
		if !valid(entry.Result) {
			return nil, fmt.Errorf("%w: file result must be ready or failed", ErrInvalidCallback)
		}
		if !validRelative(entry.Path) {
			return nil, fmt.Errorf("%w: file path must be relative to the working directory", ErrInvalidCallback)
		}
		i := slices.IndexFunc(out, func(f File) bool { return f.Path == entry.Path })
		if i < 0 {
			out = append(out, File{Path: entry.Path, Class: "added", Result: entry.Result, Detail: entry.Detail})
			continue
		}
		out[i].Result, out[i].Detail = entry.Result, entry.Detail
	}
	return out, nil
}

// Resolved reports whether every held file has a result, and whether any
// failed.
func Resolved(files []File) (done, failed bool) {
	done = true
	for _, file := range files {
		switch file.Result {
		case Pending, "":
			done = false
		case Failed:
			failed = true
		}
	}
	return done, failed
}

// Decision is the Download transition a hold outcome leads to.
type Decision struct {
	// Phase is importing, import_blocked or failed.
	Phase  string
	Detail string
}

// Failure is the decision for a hold with a failed file (DLD-079).
func (r Rule) Failure() Decision {
	if r.OnFailed == FailedFail {
		return Decision{Phase: "failed", Detail: DetailFailed}
	}
	return Decision{Phase: "import_blocked", Detail: DetailFailed}
}

// TimedOut is the decision for a hold past its deadline (DLD-080).
func (r Rule) TimedOut() Decision {
	switch r.OnTimeout {
	case TimeoutFail:
		return Decision{Phase: "failed", Detail: DetailTimeout}
	case TimeoutImportUnprocessed:
		return Decision{Phase: "importing", Detail: DetailUnprocessed}
	default:
		return Decision{Phase: "import_blocked", Detail: DetailTimeout}
	}
}
