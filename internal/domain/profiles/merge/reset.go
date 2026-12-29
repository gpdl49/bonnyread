package merge

// Reset removes patches on the selected paths of one layer and re-merges
// the entity (PRF-037). Nil paths selects the whole layer; an empty non-nil
// slice selects nothing.
func Reset(a Aggregate, layer Layer, upstream map[string]Value, patches []Patch, strategy Strategy, paths []string) (Result, error) {
	if layer != LayerLocal && layer != LayerDraft {
		return Result{}, invalid("unknown reset layer %q", layer)
	}
	selected := make(map[string]bool, len(paths))
	for _, path := range paths {
		parsed, err := ParsePath(a, path)
		if err != nil {
			return Result{}, err
		}
		if parsed.Field == "create" || parsed.Field == "delete" {
			return Result{}, invalid("cannot reset entity operation %q by path", path)
		}
		selected[path] = true
	}
	remaining := make([]Patch, 0, len(patches))
	for _, p := range patches {
		if p.Layer != layer || (paths != nil && !selected[p.Path]) {
			remaining = append(remaining, p)
		}
	}
	return Merge(upstream, remaining, strategy)
}
