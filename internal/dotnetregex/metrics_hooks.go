package dotnetregex

import "sync/atomic"

// Hooks observes regex match and cache behaviour for Prometheus (PLT-134).
// The metrics package installs them at process start. Each callback may be nil.
type Hooks struct {
	// MatchTimeout runs after each match that hits MatchTimeout.
	MatchTimeout func()
	// CustomFormatMatchTimeout runs instead of MatchTimeout for a
	// custom-format condition match (PRF-102).
	CustomFormatMatchTimeout func()
	// CardigannMatchTimeout observes timed-out replacements from Cardigann.
	CardigannMatchTimeout func()
	// PatternSlow runs the first time a compiled pattern times out (EVL-048).
	PatternSlow func()
	// CacheEvict runs once per LRU eviction.
	CacheEvict func()
}

var hooks atomic.Pointer[Hooks]

// SetHooks installs h, replacing any earlier hooks. It is safe to call while
// patterns are matching.
func SetHooks(h *Hooks) { hooks.Store(h) }

type timeoutSource int

const (
	sourceRegex timeoutSource = iota
	sourceCustomFormat
	sourceCardigann
)

func noteMatchTimeout(r *Regex, source timeoutSource) {
	h := hooks.Load()
	first := r.timeouts.Add(1) == 1
	if h == nil {
		return
	}
	if first && h.PatternSlow != nil {
		h.PatternSlow()
	}
	count := h.MatchTimeout
	switch source {
	case sourceCustomFormat:
		count = h.CustomFormatMatchTimeout
	case sourceCardigann:
		count = h.CardigannMatchTimeout
	}
	if count != nil {
		count()
	}
}

func noteCacheEvict() {
	if h := hooks.Load(); h != nil && h.CacheEvict != nil {
		h.CacheEvict()
	}
}
