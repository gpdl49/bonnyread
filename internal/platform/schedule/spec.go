package schedule

import (
	"errors"
	"fmt"
	"hash/fnv"
	"time"

	cron "github.com/netresearch/go-cron"
)

// SpecKind is how a schedule becomes due (PLT-051).
type SpecKind string

const (
	Interval SpecKind = "interval"
	Cron     SpecKind = "cron"
	Manual   SpecKind = "manual"
)

// Overlap is a schedule's dedupe policy (PLT-049).
type Overlap string

const (
	// Skip enqueues nothing while the last job is pending or running
	// (WhilePendingOrRunning).
	Skip Overlap = "skip"
	// QueueOne admits one pending job while the last one runs
	// (WhilePending).
	QueueOne Overlap = "queue_one"
)

// Spec is a parsed schedule specification.
type Spec struct {
	Kind     SpecKind
	Interval time.Duration
	cron     cron.Schedule
	location *time.Location
}

// ParseSpec parses an interval (a Go duration such as "15m"), a standard
// five-field cron expression evaluated in tz (default defaultTZ, then UTC),
// or a manual schedule that never becomes due.
func ParseSpec(kind SpecKind, spec, tz, defaultTZ string) (Spec, error) {
	switch kind {
	case Manual:
		return Spec{Kind: Manual}, nil
	case Interval:
		d, err := time.ParseDuration(spec)
		if err != nil {
			return Spec{}, fmt.Errorf("interval %q: %w", spec, err)
		}
		if d <= 0 {
			return Spec{}, fmt.Errorf("interval %q must be positive", spec)
		}
		return Spec{Kind: Interval, Interval: d}, nil
	case Cron:
		if tz == "" {
			tz = defaultTZ
		}
		location := time.UTC
		if tz != "" {
			var err error
			if location, err = time.LoadLocation(tz); err != nil {
				return Spec{}, fmt.Errorf("time zone %q: %w", tz, err)
			}
		}
		parsed, err := cron.ParseStandard(spec)
		if err != nil {
			return Spec{}, fmt.Errorf("cron %q: %w", spec, err)
		}
		return Spec{Kind: Cron, cron: parsed, location: location}, nil
	}
	return Spec{}, fmt.Errorf("unknown schedule kind %q", kind)
}

// period is the spacing that bounds jitter and interval checks: the interval,
// or the gap between the next two cron activations after now.
func (s Spec) period(now time.Time) time.Duration {
	switch s.Kind {
	case Interval:
		return s.Interval
	case Cron:
		first := s.cron.Next(now.In(s.location))
		return s.cron.Next(first).Sub(first)
	}
	return 0
}

// Next returns the next run after now, computed from now rather than from a
// missed slot so downtime coalesces into one run (PLT-048), plus the
// schedule's deterministic jitter: hash(key) mod (jitterPct% of the period),
// so the phase is stable (PLT-050). ok is false for manual schedules.
func (s Spec) Next(now time.Time, key string, jitterPct int) (time.Time, bool) {
	var next time.Time
	switch s.Kind {
	case Interval:
		next = now.Add(s.Interval)
	case Cron:
		next = s.cron.Next(now.In(s.location))
		if next.IsZero() {
			return time.Time{}, false
		}
	default:
		return time.Time{}, false
	}
	return next.Add(Jitter(key, s.period(now), jitterPct)), true
}

// Jitter is hash(key) mod (pct% of period), at millisecond resolution.
func Jitter(key string, period time.Duration, pct int) time.Duration {
	window := period.Milliseconds() * int64(pct) / 100
	if window <= 0 {
		return 0
	}
	sum := fnv.New64a()
	_, _ = sum.Write([]byte(key))
	return time.Duration(sum.Sum64()%uint64(window)) * time.Millisecond
}

// ErrInvalid reports a schedule that fails validation (PLT-053).
var ErrInvalid = errors.New("invalid schedule")
