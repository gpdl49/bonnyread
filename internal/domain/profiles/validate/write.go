package validate

import (
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
)

// CheckEdit runs merge.Edit for a user write into layer and rejects it when
// the candidate, or the effective state the re-merge will store, introduces a
// problem absent from the current effective state (PRF-035). The effective
// state is checked as well because a shadowed path (see merge.Edit) can leave
// it different from the candidate. strategy is the database's conflict
// strategy. On rejection the result is zero and the error is an *Error.
func CheckEdit(db *Database, self int64, a merge.Aggregate, layer merge.Layer, strategy merge.Strategy,
	upstream map[string]merge.Value, patches []merge.Patch, candidate map[string]merge.Value,
) (merge.EditResult, error) {
	result, err := merge.Edit(a, layer, upstream, patches, candidate)
	if err != nil {
		return merge.EditResult{}, err
	}
	current, err := merge.Merge(upstream, patches, strategy)
	if err != nil {
		return merge.EditResult{}, err
	}
	next := make([]merge.Patch, 0, len(patches)+len(result.Patches))
	for _, p := range patches {
		if p.Layer != layer {
			next = append(next, p)
		}
	}
	next = append(next, result.Patches...)
	after, err := merge.Merge(upstream, next, strategy)
	if err != nil {
		return merge.EditResult{}, err
	}
	before := Validate(db, self, a, current.Effective)
	problems := Introduced(before, current.Effective, Validate(db, self, a, candidate), candidate)
	for _, p := range Introduced(before, current.Effective, Validate(db, self, a, after.Effective), after.Effective) {
		if !slices.Contains(problems, p) {
			problems = append(problems, p)
		}
	}
	if err := reject(problems); err != nil {
		return merge.EditResult{}, err
	}
	return result, nil
}

// CheckResolution runs merge.ResolveConflicts and rejects the whole batch
// when the resolved effective state introduces a problem absent from the
// current effective state. Taking upstream for one path can combine with a
// kept value on another path into an invalid aggregate (for example a kept
// second cutoff item list against upstream scores, or a kept score whose
// custom format upstream removed). On rejection the result is zero and the
// error is an *Error.
func CheckResolution(db *Database, self int64, a merge.Aggregate, upstream map[string]merge.Value,
	patches []merge.Patch, strategy merge.Strategy, requests []merge.ResolutionRequest,
) (merge.Result, error) {
	resolved, err := merge.ResolveConflicts(upstream, patches, strategy, requests)
	if err != nil {
		return merge.Result{}, err
	}
	return checkMergedWrite(db, self, a, upstream, patches, strategy, resolved)
}

// CheckReset checks that removing the selected patches does not expose a new
// validation problem in the resulting effective entity.
func CheckReset(db *Database, self int64, a merge.Aggregate, layer merge.Layer, strategy merge.Strategy,
	upstream map[string]merge.Value, patches []merge.Patch, paths []string,
) (merge.Result, error) {
	reset, err := merge.Reset(a, layer, upstream, patches, strategy, paths)
	if err != nil {
		return merge.Result{}, err
	}
	return checkMergedWrite(db, self, a, upstream, patches, strategy, reset)
}

func checkMergedWrite(db *Database, self int64, a merge.Aggregate, upstream map[string]merge.Value,
	patches []merge.Patch, strategy merge.Strategy, next merge.Result,
) (merge.Result, error) {
	current, err := merge.Merge(upstream, patches, strategy)
	if err != nil {
		return merge.Result{}, err
	}
	problems := Introduced(Validate(db, self, a, current.Effective), current.Effective,
		Validate(db, self, a, next.Effective), next.Effective)
	if err := reject(problems); err != nil {
		return merge.Result{}, err
	}
	return next, nil
}
