package merge

import (
	"maps"
	"slices"
)

// EditResult is the patch change of one user write (PRF-035).
type EditResult struct {
	// Patches is the complete set of target-layer patches after the write,
	// sorted by path. The caller stores it in place of the layer's previous
	// patches on this entity.
	Patches []Patch
	// Deleted lists the previous target-layer patches the write removes,
	// sorted by path.
	Deleted []Patch
	// Shadowed lists, sorted, the paths whose effective value after the
	// re-merge will still differ from the candidate. See Edit.
	Shadowed []string
}

// Edit computes the path-level patch change of a user write into layer
// (PRF-035, design/profiles.md §3.3.3). It does no validation of the
// candidate aggregate beyond its paths and value types: CHECK rules,
// references, regex compilation and name uniqueness belong to the caller,
// as do entity-level create and delete patches, which Edit rejects.
//
// upstream maps each present path of the upstream entity to its value.
// patches holds the stored patches of the entity in every layer. candidate
// maps each present path of the edited entity to its value: a full editor
// document, or the caller's field ops applied to the effective state. A
// tag is present as "tags[<tag>]" with value true.
//
// For each path, Edit compares the candidate with the effective state without
// the target layer: upstream, then the stored patches of the layers below it
// (PRF-036). Patches of layers above the target are ignored and left alone.
//
//   - Candidate equals that state: the layer has no change at the path, and
//     an existing target-layer patch there is deleted.
//   - Otherwise an existing target-layer patch takes the candidate value and
//     keeps its base, state and any pending conflict; with no patch, a new
//     active patch is created with base = the upstream value (Absent if
//     none).
//   - A patch whose value would equal its base is deleted, or not created.
//
// The operation follows the value: remove when the candidate is absent, add
// for a present tag, set for a field, and for a keyed member add when its
// base is absent and set otherwise.
//
// The result does not depend on the order of patches or of map iteration,
// and the inputs are not modified. Edit does not re-merge: the caller
// re-merges this entity only with Merge, and never replays (PRF-020).
//
// Unresolved semantics, reported rather than decided:
//   - The cancel-out rule can leave the candidate unexpressed. A local patch
//     whose value equals its base (the upstream value) is deleted even when a
//     draft below it holds another value, and a local patch equal to the
//     upstream value is satisfied on the re-merge (PRF-038), so the draft
//     shows through. Likewise a pending patch set back to its old base is
//     deleted, and upstream shows through. Such paths are listed in
//     Shadowed, computed as the re-merge under ask or override would leave
//     them.
//   - A published draft that is edited again keeps its published state.
func Edit(a Aggregate, layer Layer, upstream map[string]Value, patches []Patch, candidate map[string]Value) (EditResult, error) {
	below, err := layerBelow(layer)
	if err != nil {
		return EditResult{}, err
	}
	present := func(m map[string]Value) map[string]Value {
		out := maps.Clone(m)
		maps.DeleteFunc(out, func(_ string, v Value) bool { return v.IsAbsent() })
		return out
	}
	upstream, candidate = present(upstream), present(candidate)

	// Effective state without the target layer, and the target-layer patches.
	lower := maps.Clone(upstream)
	var lowerPatches []Patch
	existing := map[string]Patch{}
	seen := map[[2]string]bool{}
	for _, p := range patches {
		if err := ValidatePatch(a, p); err != nil {
			return EditResult{}, err
		}
		if p.Op == OpCreate || p.Op == OpDelete {
			return EditResult{}, invalid("entity-level %s patches are not edited by path", p.Op)
		}
		key := [2]string{string(p.Layer), p.Path}
		if seen[key] {
			return EditResult{}, invalid("two %s patches on path %q", p.Layer, p.Path)
		}
		seen[key] = true
		switch {
		case p.Layer == layer:
			existing[p.Path] = p
		case p.Layer == below:
			lowerPatches = append(lowerPatches, p)
			if p.Value.IsAbsent() {
				delete(lower, p.Path)
			} else {
				lower[p.Path] = p.Value
			}
		}
	}

	paths := map[string]bool{}
	for _, m := range []map[string]Value{lower, candidate} {
		for path := range m {
			paths[path] = true
		}
	}
	for path := range existing {
		paths[path] = true
	}

	var result EditResult
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		parsed, err := ParsePath(a, path)
		if err != nil {
			return EditResult{}, err
		}
		spec, err := a.spec(parsed.Field)
		if err != nil {
			return EditResult{}, err
		}
		if spec.kind == kindEntity {
			return EditResult{}, invalid("entity-level path %q is not edited by path", path)
		}
		want := candidate[path]
		old, had := existing[path]
		var next Patch
		switch {
		case want == lower[path]:
			// No change against the layers below.
		case had:
			next = old
			next.Value = want
		default:
			next = Patch{Layer: layer, Path: path, Base: upstream[path], Value: want, State: StateActive}
		}
		keep := next.Layer != "" && next.Value != next.Base
		if keep {
			next.Op = editOp(spec.kind, next.Base, want)
			if err := ValidatePatch(a, next); err != nil {
				return EditResult{}, err
			}
			result.Patches = append(result.Patches, next)
		}
		if had && !keep {
			result.Deleted = append(result.Deleted, old)
		}
	}

	// The effective state the re-merge will produce. Ask and override keep
	// the user's value of every non-satisfied patch.
	merged, err := Merge(upstream, append(lowerPatches, result.Patches...), StrategyAsk)
	if err != nil {
		return EditResult{}, err
	}
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		if merged.Effective[path] != candidate[path] {
			result.Shadowed = append(result.Shadowed, path)
		}
	}
	return result, nil
}

func layerBelow(layer Layer) (Layer, error) {
	switch layer {
	case LayerLocal:
		return LayerDraft, nil
	case LayerDraft:
		return "", nil
	}
	return "", invalid("unknown layer %q", layer)
}

func editOp(kind fieldKind, base, value Value) Op {
	switch {
	case value.IsAbsent():
		return OpRemove
	case kind == kindTag:
		return OpAdd
	case kind == kindScalar:
		return OpSet
	case base.IsAbsent():
		return OpAdd
	default:
		return OpSet
	}
}
