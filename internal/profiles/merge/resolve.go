package merge

import (
	"errors"
	"fmt"
)

// ErrStaleConflict reports a resolution targeting a patch that is no longer
// pending or is absent from the entity's current patch set.
var ErrStaleConflict = errors.New("profile patch has no pending conflict")

// ResolutionRequest selects a pending patch by layer and path within an
// entity. The same path may have a pending patch in each layer.
type ResolutionRequest struct {
	Layer      Layer
	Path       string
	Resolution Resolution
}

type patchKey struct {
	layer Layer
	path  string
}

// ResolveConflicts applies decisions in the re-merge of one
// entity (PRF-042). It uses the current upstream and stored patches. The
// result has the same order and layer precedence as Merge. Unselected
// patches follow the ordinary merge rules. An invalid or stale selection
// fails the entire batch with a zero result. An empty batch is equivalent
// to Merge. Inputs are never modified.
//
// PRF-042 requires current upstream values and leaves conflict snapshot
// matching unspecified. A still-pending selection uses its current patch
// and upstream even if either changed since listing. A caller that requires
// snapshot matching must check it before resolution. A pull that already
// cleared a conflict under PRF-044 leaves a stale selection.
//
// PRF-041 describes take as exposing upstream. With a local patch removed,
// the upstream → draft → local order can instead expose a surviving draft.
// Likewise, resolving a draft can leave a local value effective. The result
// reflects that layer order and leaves any other pending decision in place.
//
// PRF-038 treats a missing member as a missing target, while PRF-047
// describes detaching a removed entity. For keep this preserves the
// existing NeedsDetach outcome. Member-specific detach semantics and
// whole-entity actions remain open.
func ResolveConflicts(upstream map[string]Value, patches []Patch, strategy Strategy, requests []ResolutionRequest) (Result, error) {
	resolutions := make(map[patchKey]Resolution, len(requests))
	for _, request := range requests {
		key := patchKey{request.Layer, request.Path}
		if err := validateHeader(Patch{Layer: key.layer, Path: key.path, State: StatePending}); err != nil {
			return Result{}, err
		}
		if _, duplicate := resolutions[key]; duplicate {
			return Result{}, invalid("two resolutions for the %s patch on path %q", key.layer, key.path)
		}
		resolutions[key] = request.Resolution
	}
	return mergeWithResolutions(upstream, patches, strategy, resolutions)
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
	return resolvePending(p, upstream, resolution)
}

func resolvePending(p Patch, upstream Value, resolution Resolution) (Outcome, error) {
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

func staleConflict(key patchKey) error {
	return fmt.Errorf("%w: %s patch on path %q", ErrStaleConflict, key.layer, key.path)
}
