package importpipeline

import (
	"slices"
	"time"
)

// ReasonClass is the download lifecycle's class of a rejection code
// (05-downloads.md DLD-084). It extends the importer's Class with
// content_blocked, overridable and not_wanted, and adds partial for an
// outcome that imported only some targets.
type ReasonClass string

const (
	ClassContentBlocked ReasonClass = "content_blocked"
	ClassPermanent      ReasonClass = "permanent"
	ClassOverridable    ReasonClass = "overridable"
	ClassTransient      ReasonClass = "transient"
	ClassNeedsUser      ReasonClass = "needs_user"
	ClassNotWanted      ReasonClass = "not_wanted"
	ClassPartial        ReasonClass = "partial"
)

// ReasonClasses are the classes a reason policy row may assign.
var ReasonClasses = []ReasonClass{ClassContentBlocked, ClassPermanent, ClassOverridable, ClassTransient, ClassNeedsUser, ClassNotWanted}

// Action is what the lifecycle does with a class (DLD-085).
type Action string

const (
	// ActionFail fails the download, blocklists the release and searches
	// again.
	ActionFail Action = "fail"
	// ActionAccept re-runs the import once with the code in Overrides.
	ActionAccept Action = "accept"
	// ActionRetry keeps the download importing with transient backoff.
	ActionRetry Action = "retry"
	// ActionBlock moves the download to import_blocked and notifies once.
	ActionBlock Action = "block"
	// ActionNotWanted marks the target not_wanted without a blocklist.
	ActionNotWanted Action = "not_wanted"
)

// Actions are the actions a reason policy row may assign.
var Actions = []Action{ActionFail, ActionAccept, ActionRetry, ActionBlock, ActionNotWanted}

// defaultClasses are the DLD-084 exceptions to "the importer's class".
// Unparseable maps to needs_user (OPN-109 proposed default).
var defaultClasses = map[Code]ReasonClass{
	DangerousFile: ClassContentBlocked, ExecutableFile: ClassContentBlocked,
	UserRejectedExtension: ClassContentBlocked, NoMediaFiles: ClassContentBlocked,

	NoAudioTrack: ClassPermanent, WrongMedium: ClassPermanent, NoSlotAccepts: ClassPermanent,
	ExtractCorrupt: ClassPermanent, ExtractLimitExceeded: ClassPermanent,

	SampleIndeterminate: ClassOverridable, GrabMismatch: ClassOverridable,
	FolderMismatch: ClassOverridable, UnverifiedSceneNumbering: ClassOverridable,

	FileLocked: ClassTransient, MinimumFreeSpace: ClassTransient, RootFolderMissing: ClassTransient,
	Unpacking: ClassTransient, TitleRequired: ClassTransient,

	Unparseable: ClassNeedsUser, UnknownItem: ClassNeedsUser, AmbiguousMatch: ClassNeedsUser,
	SlotAmbiguous: ClassNeedsUser, DestinationOccupied: ClassNeedsUser, SourceNotAccessible: ClassNeedsUser,
	SourceMissing: ClassNeedsUser, ProbeFailed: ClassNeedsUser, ExtractPasswordRequired: ClassNeedsUser,
	ExtractUnsupported: ClassNeedsUser, ProcessingFailed: ClassNeedsUser, ProcessingTimeout: ClassNeedsUser,

	AlreadyImported: ClassNotWanted, NotQualityUpgrade: ClassNotWanted, NotRevisionUpgrade: ClassNotWanted,
	NotCustomFormatUpgrade: ClassNotWanted, ExistingFileCoversMoreItems: ClassNotWanted,
}

// DefaultClass returns the DLD-084 class of code: the listed exception, or
// the importer's own class.
func DefaultClass(code Code) ReasonClass {
	if class, ok := defaultClasses[code]; ok {
		return class
	}
	switch Reject(code, nil).Class {
	case Transient:
		return ClassTransient
	case Permanent:
		return ClassPermanent
	default:
		return ClassNeedsUser
	}
}

// DefaultAction returns the DLD-085 action of class.
func DefaultAction(class ReasonClass) Action {
	switch class {
	case ClassContentBlocked, ClassPermanent:
		return ActionFail
	case ClassOverridable:
		return ActionAccept
	case ClassTransient:
		return ActionRetry
	case ClassNotWanted:
		return ActionNotWanted
	default:
		return ActionBlock
	}
}

// ReasonPolicy is one ImportReasonPolicy row: a user override of the class
// or action of a single code (DLD-084). Empty fields keep the default.
type ReasonPolicy struct {
	Code   Code        `json:"code"`
	Class  ReasonClass `json:"class,omitempty"`
	Action Action      `json:"action,omitempty"`
}

// Valid reports whether the row names a known code and known values.
func (r ReasonPolicy) Valid() bool {
	return Known(r.Code) && (r.Class == "" || slices.Contains(ReasonClasses, r.Class)) &&
		(r.Action == "" || slices.Contains(Actions, r.Action)) && (r.Class != "" || r.Action != "")
}

// Policy is the effective reason policy of one import.
type Policy struct {
	// Rows are the user's ImportReasonPolicy rows, at most one per code.
	Rows []ReasonPolicy
	// Honours reports whether the importer can accept code in Overrides.
	// An overridable code the importer cannot honour needs the user, so
	// accepting it never loops. Nil honours nothing.
	Honours func(Code) bool
}

func (p Policy) row(code Code) (ReasonPolicy, bool) {
	i := slices.IndexFunc(p.Rows, func(r ReasonPolicy) bool { return r.Code == code })
	if i < 0 {
		return ReasonPolicy{}, false
	}
	return p.Rows[i], true
}

// Class returns the effective class of code.
func (p Policy) Class(code Code) ReasonClass {
	class := DefaultClass(code)
	if row, ok := p.row(code); ok && row.Class != "" {
		class = row.Class
	}
	if class == ClassOverridable && (p.Honours == nil || !p.Honours(code)) {
		return ClassNeedsUser
	}
	return class
}

// Action returns the effective action of code.
func (p Policy) Action(code Code) Action {
	class := p.Class(code)
	action := DefaultAction(class)
	if row, ok := p.row(code); ok && row.Action != "" {
		action = row.Action
	}
	if action == ActionAccept && (p.Honours == nil || !p.Honours(code)) {
		return ActionBlock
	}
	return action
}

// Next is the lifecycle step an outcome leads to (DLD-086).
type Next string

const (
	// NextRerun re-enqueues the import with Lifecycle.Overrides.
	NextRerun Next = "rerun"
	// NextFail fails the download (with blocklist and search).
	NextFail Next = "fail"
	// NextImported moves the download to imported.
	NextImported Next = "imported"
	// NextPartial moves the download to import_blocked(partial) (DLD-087).
	NextPartial Next = "partial"
	// NextRetry keeps the download importing with backoff.
	NextRetry Next = "retry"
	// NextBlocked moves the download to import_blocked and notifies once.
	NextBlocked Next = "blocked"
)

// TargetDecision is a target's outcome as the lifecycle records it.
type TargetDecision struct {
	Target Target `json:"target"`
	Result Result `json:"result"`
	Reason Code   `json:"reason,omitempty"`
}

// Lifecycle is what the download lifecycle does with an outcome (DLD-086).
type Lifecycle struct {
	Next Next
	// Code is the deciding rejection, empty when the download imported
	// without one.
	Code  Code
	Class ReasonClass
	// Overrides is the full override set for a rerun.
	Overrides []Code
	// Blocklist and Search accompany a failure (DLD-085).
	Blocklist, Search bool
	// NotAnUpgrade marks an imported download whose targets were all
	// not_wanted (DLD-086 step 4).
	NotAnUpgrade bool
	Targets      []TargetDecision
}

// classPrecedence orders the classes of rejected targets (DLD-086 step 6).
var classPrecedence = []ReasonClass{ClassContentBlocked, ClassPermanent, ClassNeedsUser, ClassTransient}

// Decide applies DLD-086 to an outcome. overrides are the codes already in
// the request's Overrides.
func Decide(o Outcome, overrides []Code, p Policy) Lifecycle {
	// Step 1: accept an overridable rejection once.
	all := slices.Clone(o.Rejections)
	for _, t := range o.Targets {
		if t.Result != ResultImported {
			all = append(all, t.Rejections...)
		}
	}
	for _, r := range all {
		if r.Benign || p.Action(r.Code) != ActionAccept || slices.Contains(overrides, r.Code) {
			continue
		}
		next := append(slices.Clone(overrides), r.Code)
		slices.Sort(next)
		return Lifecycle{Next: NextRerun, Code: r.Code, Class: ClassOverridable, Overrides: slices.Compact(next)}
	}
	// Step 2: a content-blocked request fails the download.
	for _, r := range o.Rejections {
		if r.Scope == ScopeRequest && p.Class(r.Code) == ClassContentBlocked {
			return Lifecycle{Next: NextFail, Code: r.Code, Class: ClassContentBlocked, Blocklist: true, Search: true,
				Targets: rejectAll(o.Targets, r.Code)}
		}
	}
	// Step 3: per-target outcomes. A request-scope rejection rejects every
	// target that did not import.
	l := Lifecycle{}
	imported, rejected := 0, []Rejection{}
	for _, t := range o.Targets {
		d := TargetDecision{Target: t.Target, Result: t.Result}
		switch t.Result {
		case ResultImported:
			imported++
		case ResultSkipped:
		default:
			rs := append(slices.Clone(o.Rejections), t.Rejections...)
			if r, ok := deciding(rs, p); ok {
				d.Result, d.Reason = ResultRejected, r.Code
				rejected = append(rejected, r)
			} else {
				d.Result = ResultNotWanted
				if len(rs) > 0 {
					d.Reason = rs[0].Code
				}
			}
		}
		l.Targets = append(l.Targets, d)
	}
	if len(o.Targets) == 0 {
		if r, ok := deciding(o.Rejections, p); ok {
			rejected = append(rejected, r)
		}
	}
	switch {
	case len(rejected) == 0:
		// Step 4.
		l.Next, l.NotAnUpgrade = NextImported, imported == 0 && len(o.Targets) > 0
	case imported > 0:
		// Step 5.
		l.Next, l.Code, l.Class = NextPartial, rejected[0].Code, ClassPartial
	default:
		// Step 6.
		r, _ := deciding(rejected, p)
		l.Code, l.Class = r.Code, p.Class(r.Code)
		switch p.Action(r.Code) {
		case ActionFail:
			l.Next, l.Blocklist, l.Search = NextFail, true, true
		case ActionRetry:
			l.Next = NextRetry
		default:
			l.Next = NextBlocked
		}
	}
	return l
}

// deciding returns the highest-precedence rejection that is not benign and
// not not_wanted, or false when the target is only not wanted.
func deciding(rs []Rejection, p Policy) (Rejection, bool) {
	best, rank := Rejection{}, len(classPrecedence)
	for _, r := range rs {
		if r.Benign || p.Action(r.Code) == ActionNotWanted {
			continue
		}
		i := slices.Index(classPrecedence, p.Class(r.Code))
		if i < 0 {
			// overridable already accepted, or an unknown class: the user
			// decides.
			i = slices.Index(classPrecedence, ClassNeedsUser)
		}
		if i < rank {
			best, rank = r, i
		}
	}
	return best, rank < len(classPrecedence)
}

func rejectAll(targets []TargetResult, code Code) []TargetDecision {
	out := make([]TargetDecision, 0, len(targets))
	for _, t := range targets {
		out = append(out, TargetDecision{Target: t.Target, Result: ResultRejected, Reason: code})
	}
	return out
}

// Transient backoff (DLD-085): 1, 5, 15 and 60 minutes, then doubling to a
// cap of 6 h, for at most 24 h in total.
const (
	TransientBudget   = 24 * time.Hour
	transientDelayCap = 6 * time.Hour
)

var transientSteps = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

// TransientDelay returns the wait before the next attempt of an import that
// has retried a transient rejection for elapsed since its first attempt,
// or false once the budget is spent and the download must move to
// import_blocked(transient_exhausted). The schedule is a function of the
// elapsed time, so a restarted or reclaimed job continues where it was. The
// last wait ends at the budget, so the final attempt runs at 24 h.
func TransientDelay(elapsed time.Duration) (time.Duration, bool) {
	if elapsed >= TransientBudget {
		return 0, false
	}
	var sum time.Duration
	step := transientSteps[0]
	for i := 0; ; i++ {
		if i < len(transientSteps) {
			step = transientSteps[i]
		} else {
			step = min(step*2, transientDelayCap)
		}
		sum += step
		if sum > elapsed {
			break
		}
	}
	return min(step, TransientBudget-elapsed), true
}
