// Package refresh plans and runs metadata refreshes: change feeds mark refresh
// roots due, age-based policies schedule the rest, and a worker re-assembles
// a root and applies it only when its document changed (MET-070 to MET-077).
package refresh

import (
	"strings"
	"time"
)

// Policy is a refresh root's schedule (MET-072).
type Policy string

const (
	TVContinuing Policy = "tv_continuing"
	TVEnded      Policy = "tv_ended"
	Movie        Policy = "movie"
)

// Priority orders due roots (08-metadata.md MetadataRefresh).
type Priority string

const (
	PriorityInteractive Priority = "interactive"
	PriorityChange      Priority = "change"
	PriorityDue         Priority = "due"
	PriorityBackground  Priority = "background"
)

// Priorities lists the priorities from first served to last (MET-074).
var Priorities = []Priority{PriorityInteractive, PriorityChange, PriorityDue, PriorityBackground}

const (
	day = 24 * time.Hour
	// tvContinuingFloor is the least time between two refreshes of a
	// continuing series, also when its change feed fires (MET-072).
	tvContinuingFloor = 6 * time.Hour
	// Jitter spreads next_due_at by ±10 % (MET-073).
	Jitter = 0.10
	// TermsMargin is how long before a terms deadline a root must have been
	// refreshed (MET-065, MET-073).
	TermsMargin = 7 * day
)

// TVFacts are what the TV policies read from an assembled series.
type TVFacts struct {
	// Ended is TVDB's "Ended" status.
	Ended bool
	// LastAired is the latest air date on or before today, if any.
	LastAired *time.Time
	// PendingTitle is set when an episode has aired and is still titled
	// "TBA" or "TBD", or has no title.
	PendingTitle bool
}

// PendingTitle reports whether an episode title is a placeholder.
func PendingTitle(name string) bool {
	name = strings.TrimSpace(name)
	return name == "" || strings.EqualFold(name, "TBA") || strings.EqualFold(name, "TBD")
}

// TVPolicy returns the policy of a series.
func TVPolicy(facts TVFacts) Policy {
	if facts.Ended {
		return TVEnded
	}
	return TVContinuing
}

// TVInterval is the age-based interval of a series when no change feed
// marks it due earlier (MET-072).
func TVInterval(facts TVFacts, now time.Time) time.Duration {
	if facts.Ended {
		if facts.LastAired != nil && now.Sub(*facts.LastAired) < 30*day {
			return 7 * day
		}
		return 30 * day
	}
	if facts.PendingTitle {
		return tvContinuingFloor
	}
	return day
}

// MovieInterval is the age-based interval of a movie: 30 days while any
// release date is within 30 days of now, else 90 days (MET-072).
func MovieInterval(releases []time.Time, now time.Time) time.Duration {
	for _, release := range releases {
		if d := release.Sub(now); d <= 30*day && d >= -30*day {
			return 30 * day
		}
	}
	return 90 * day
}

// Floor is the least time between two refreshes of a root under policy.
// A change feed does not mark a root due before last_success_at + Floor.
func Floor(policy Policy) time.Duration {
	if policy == TVContinuing {
		return tvContinuingFloor
	}
	return 0
}

// NextDue spreads interval by ±10 % and caps the result at the terms
// deadline less seven days, but never before now (MET-073). random returns a
// value in [0, 1).
func NextDue(interval time.Duration, now time.Time, termsDeadline *time.Time, random func() float64) time.Time {
	spread := 1 - Jitter + 2*Jitter*random()
	due := now.Add(time.Duration(float64(interval) * spread))
	if termsDeadline != nil {
		if latest := termsDeadline.Add(-TermsMargin); latest.Before(due) {
			due = latest
		}
	}
	if due.Before(now) {
		due = now
	}
	return due.UTC()
}

// Backoff is the retry delay after the n-th consecutive failure: 15 minutes
// doubling to at most a day.
func Backoff(failures int) time.Duration {
	wait := 15 * time.Minute
	for i := 1; i < failures && wait < day; i++ {
		wait *= 2
	}
	return min(wait, day)
}
