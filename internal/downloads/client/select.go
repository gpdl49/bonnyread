package client

import (
	"slices"
	"strings"
)

// Candidate is one configured client as selection sees it (DLD-023).
type Candidate struct {
	ID       string
	Protocol Protocol
	Enabled  bool
	// Priority groups clients; a lower value is tried first.
	Priority int
	// Tags restrict the client to releases carrying one of them. An untagged
	// client is the fallback.
	Tags []string
}

// Routing carries a grab's client-routing hints (DLD-009).
type Routing struct {
	Protocol Protocol
	Tags     []string
	// Override is the per-indexer client override, if any.
	Override string
}

// Cursors is the stored round-robin position per priority group.
type Cursors map[int]int

// Select orders the clients a submit tries (DLD-023): filter by protocol,
// then by tags (a tagged client needs a matching tag; untagged clients are
// the fallback when no tagged client matches), then apply the per-indexer
// override, then order by priority group and rotate within each group from
// its cursor. It returns the ordered list and the cursors to store after a
// successful add through the first client of a group.
func Select(candidates []Candidate, routing Routing, cursors Cursors) []Candidate {
	var tagged, untagged []Candidate
	for _, c := range candidates {
		if !c.Enabled || c.Protocol != routing.Protocol {
			continue
		}
		switch {
		case len(c.Tags) == 0:
			untagged = append(untagged, c)
		case sharesTag(c.Tags, routing.Tags):
			tagged = append(tagged, c)
		}
	}
	pool := tagged
	if len(pool) == 0 {
		pool = untagged
	}
	if routing.Override != "" {
		// The override names one client; it is used when it serves the
		// protocol, whatever its tags.
		i := slices.IndexFunc(candidates, func(c Candidate) bool {
			return c.ID == routing.Override && c.Enabled && c.Protocol == routing.Protocol
		})
		if i < 0 {
			return nil
		}
		return []Candidate{candidates[i]}
	}
	slices.SortStableFunc(pool, func(a, b Candidate) int {
		if a.Priority != b.Priority {
			return a.Priority - b.Priority
		}
		return strings.Compare(a.ID, b.ID)
	})
	ordered := make([]Candidate, 0, len(pool))
	for start := 0; start < len(pool); {
		end := start
		for end < len(pool) && pool[end].Priority == pool[start].Priority {
			end++
		}
		group := pool[start:end]
		offset := 0
		if len(group) > 0 {
			offset = cursors[group[0].Priority] % len(group)
			if offset < 0 {
				offset += len(group)
			}
		}
		ordered = append(ordered, group[offset:]...)
		ordered = append(ordered, group[:offset]...)
		start = end
	}
	return ordered
}

// Advance returns the cursors after an add succeeded through chosen, so the
// next submit starts with the following client of chosen's group.
func Advance(candidates []Candidate, routing Routing, cursors Cursors, chosen string) Cursors {
	next := Cursors{}
	for k, v := range cursors {
		next[k] = v
	}
	// The base order (no rotation) gives each client's index in its group.
	base := Select(candidates, Routing{Protocol: routing.Protocol, Tags: routing.Tags}, nil)
	i := slices.IndexFunc(base, func(c Candidate) bool { return c.ID == chosen })
	if i < 0 {
		return next
	}
	priority, first, size := base[i].Priority, i, 0
	for first > 0 && base[first-1].Priority == priority {
		first--
	}
	for j := first; j < len(base) && base[j].Priority == priority; j++ {
		size++
	}
	next[priority] = (i - first + 1) % size
	return next
}

func sharesTag(have, want []string) bool {
	for _, tag := range have {
		if slices.Contains(want, tag) {
			return true
		}
	}
	return false
}
