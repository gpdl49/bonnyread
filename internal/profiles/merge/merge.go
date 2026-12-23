// Package merge holds the pure rules that combine an upstream profile
// aggregate with user patches: classification, conflict strategies and
// conflict resolution (07-profiles §3.7). It performs no I/O.
//
// It covers patches on paths inside an entity that upstream still has.
// Entity-level create and delete patches, and entities that upstream removed
// (PRF-046 to PRF-048), are rejected or left to the caller.
package merge

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// Layer is the patch layer. Layers apply upstream, then draft, then local
// (PRF-036).
type Layer string

const (
	LayerDraft Layer = "draft"
	LayerLocal Layer = "local"
)

// Op is a patch operation on a path. Add and remove act on one collection
// member, such as a tag or a condition.
type Op string

const (
	OpSet    Op = "set"
	OpAdd    Op = "add"
	OpRemove Op = "remove"
	// OpCreate and OpDelete act on a whole entity. Merge rejects them.
	OpCreate Op = "create"
	OpDelete Op = "delete"
)

// State is the stored patch state.
type State string

const (
	StateActive    State = "active"
	StatePending   State = "pending"
	StatePublished State = "published"
)

// Strategy is a database's conflict strategy (PRF-041).
type Strategy string

const (
	StrategyOverride Strategy = "override"
	StrategyAlign    Strategy = "align"
	StrategyAsk      Strategy = "ask"
)

// Resolution is a user's answer to a pending conflict (PRF-042).
type Resolution string

const (
	ResolutionKeep Resolution = "keep"
	ResolutionTake Resolution = "take"
)

// Class is the classification of a patch against upstream (PRF-038).
type Class string

const (
	ClassSatisfied     Class = "satisfied"
	ClassClean         Class = "clean"
	ClassMissingTarget Class = "missing_target"
	ClassGuardMismatch Class = "guard_mismatch"
)

// Event is the patch event to record; empty means none.
type Event string

const (
	EventNone      Event = ""
	EventSatisfied Event = "satisfied"
	EventRebased   Event = "rebased"
	EventAligned   Event = "aligned"
	EventPending   Event = "pending"
	EventResolved  Event = "resolved"
)

// Patch is one intent on one path of one entity (PRF-032). Path is the
// text form of a Path, such as "scores[7][*]" or "tags[hdr]". Base is the upstream value the
// intent was written against. Value is absent only for OpRemove and OpDelete.
// Merge does not interpret paths; ValidatePatch checks them.
type Patch struct {
	Layer Layer
	Op    Op
	Path  string
	Base  Value
	Value Value
	State State
	// Conflict and PendingUpstream are set only while State is pending.
	Conflict        Class
	PendingUpstream Value
}

// Outcome is what happens to one patch.
type Outcome struct {
	// Patch is the patch to store, or the deleted patch when Deleted is set.
	Patch   Patch
	Class   Class
	Event   Event
	Deleted bool
	// NeedsDetach asks the caller to detach the entity so that the patch
	// keeps a target (PRF-041 missing_target, PRF-047).
	NeedsDetach bool
}

// Result is the outcome of merging one entity.
type Result struct {
	// Effective holds the effective value of every present path.
	Effective map[string]Value
	// Outcomes has one entry per input patch, by path, then draft before
	// local.
	Outcomes []Outcome
}

// ErrInvalidPatch reports a patch, strategy or resolution that cannot be
// applied.
var ErrInvalidPatch = errors.New("invalid profile patch")

// Merge re-merges one entity that upstream still has. upstream maps each
// present path to its value. The inputs are not modified, and the result does
// not depend on the order of patches. Both layers are classified against
// upstream, never against each other.
func Merge(upstream map[string]Value, patches []Patch, strategy Strategy) (Result, error) {
	switch strategy {
	case StrategyOverride, StrategyAlign, StrategyAsk:
	default:
		return Result{}, invalid("unknown conflict strategy %q", strategy)
	}
	ordered := slices.Clone(patches)
	slices.SortStableFunc(ordered, func(a, b Patch) int {
		// "draft" sorts before "local", which is also the merge order.
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Layer, b.Layer))
	})
	result := Result{Effective: make(map[string]Value, len(upstream)), Outcomes: make([]Outcome, 0, len(ordered))}
	maps.Copy(result.Effective, upstream)
	maps.DeleteFunc(result.Effective, func(_ string, v Value) bool { return v.IsAbsent() })
	for i, p := range ordered {
		if err := validate(p); err != nil {
			return Result{}, err
		}
		if i > 0 && ordered[i-1].Path == p.Path && ordered[i-1].Layer == p.Layer {
			return Result{}, invalid("two %s patches on path %q", p.Layer, p.Path)
		}
		outcome := mergeOne(p, upstream[p.Path], strategy)
		result.Outcomes = append(result.Outcomes, outcome)
		switch {
		case outcome.Deleted:
		case p.Value.IsAbsent():
			delete(result.Effective, p.Path)
		default:
			result.Effective[p.Path] = p.Value
		}
	}
	return result, nil
}

// Resolve applies a user's answer to a pending patch, against the upstream
// value current at resolution time (PRF-042).
func Resolve(p Patch, upstream Value, resolution Resolution) (Outcome, error) {
	if err := validate(p); err != nil {
		return Outcome{}, err
	}
	if p.State != StatePending {
		return Outcome{}, invalid("the patch on path %q has no pending conflict", p.Path)
	}
	var outcome Outcome
	class := classify(p, upstream)
	switch resolution {
	case ResolutionKeep:
		if class == ClassSatisfied {
			outcome = remove(p, class)
		} else {
			outcome = override(p, upstream, class)
		}
	case ResolutionTake:
		outcome = remove(p, class)
	default:
		return Outcome{}, invalid("unknown resolution %q", resolution)
	}
	outcome.Event = EventResolved
	return outcome, nil
}

// classify follows the order of PRF-038: an upstream that reached the
// intended value is satisfied even when it also equals the base.
func classify(p Patch, upstream Value) Class {
	switch {
	case upstream == p.Value:
		return ClassSatisfied
	case upstream == p.Base:
		return ClassClean
	case upstream.IsAbsent():
		return ClassMissingTarget
	default:
		return ClassGuardMismatch
	}
}

func mergeOne(p Patch, upstream Value, strategy Strategy) Outcome {
	class := classify(p, upstream)
	switch class {
	case ClassSatisfied:
		outcome := remove(p, class)
		outcome.Event = EventSatisfied
		return outcome
	case ClassClean:
		// A pending conflict that upstream reverted becomes active (PRF-044).
		if p.State == StatePending {
			p = activate(p)
		}
		return Outcome{Patch: p, Class: class}
	}
	// Drafts always ask (PRF-043). A conflict that is already pending waits
	// for the user even if the strategy changed since (PRF-042).
	if p.Layer == LayerDraft || p.State == StatePending {
		strategy = StrategyAsk
	}
	switch strategy {
	case StrategyOverride:
		outcome := override(p, upstream, class)
		if class == ClassGuardMismatch {
			outcome.Event = EventRebased
		}
		return outcome
	case StrategyAlign:
		outcome := remove(p, class)
		outcome.Event = EventAligned
		return outcome
	default:
		return ask(p, upstream, class)
	}
}

// override keeps the user's value. A missing target keeps its base: the
// caller detaches the entity instead.
func override(p Patch, upstream Value, class Class) Outcome {
	p = activate(p)
	if class == ClassGuardMismatch {
		p.Base = upstream
	}
	return Outcome{Patch: p, Class: class, NeedsDetach: class == ClassMissingTarget}
}

// ask leaves the user's value in effect. It reports the pending event only
// for a new conflict or a new upstream value, so a repeated merge is a no-op
// (PRF-027).
func ask(p Patch, upstream Value, class Class) Outcome {
	outcome := Outcome{Class: class, NeedsDetach: class == ClassMissingTarget}
	if p.State != StatePending || p.Conflict != class || p.PendingUpstream != upstream {
		outcome.Event = EventPending
	}
	p.State, p.Conflict, p.PendingUpstream = StatePending, class, upstream
	outcome.Patch = p
	return outcome
}

func remove(p Patch, class Class) Outcome {
	return Outcome{Patch: p, Class: class, Deleted: true}
}

func activate(p Patch) Patch {
	p.State, p.Conflict, p.PendingUpstream = StateActive, "", Absent
	return p
}

func validateHeader(p Patch) error {
	if p.Path == "" {
		return invalid("a patch has no path")
	}
	switch p.Layer {
	case LayerDraft, LayerLocal:
	default:
		return invalid("unknown layer %q on path %q", p.Layer, p.Path)
	}
	switch p.State {
	case StateActive, StatePending, StatePublished:
	default:
		return invalid("unknown state %q on path %q", p.State, p.Path)
	}
	return nil
}

func validate(p Patch) error {
	if err := validateHeader(p); err != nil {
		return err
	}
	switch p.Op {
	case OpSet, OpAdd:
		if p.Value.IsAbsent() {
			return invalid("%s on path %q has no value", p.Op, p.Path)
		}
	case OpRemove:
		if !p.Value.IsAbsent() {
			return invalid("remove on path %q has a value", p.Path)
		}
	default:
		return invalid("unsupported operation %q on path %q", p.Op, p.Path)
	}
	return nil
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidPatch, fmt.Sprintf(format, args...))
}
