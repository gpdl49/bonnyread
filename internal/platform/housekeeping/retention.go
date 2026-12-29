package housekeeping

import "time"

// Job retention defaults (PLT-044, OPN-069).
const (
	CompletedJobRetention = 7 * 24 * time.Hour
	CancelledJobRetention = 7 * 24 * time.Hour
	FailedJobRetention    = 14 * 24 * time.Hour
)

// Change-log retention (PLT-070).
const (
	ChangeLogMinAge     = 10 * time.Minute
	ChangeLogKeepNewest = 50_000
)

// Retention bundles configurable housekeeping horizons. Zero values mean the
// package defaults above.
type Retention struct {
	CompletedJobs time.Duration
	CancelledJobs time.Duration
	FailedJobs    time.Duration
	ChangeLogAge  time.Duration
	ChangeLogKeep int
}

// CompletedJobHorizon returns the retention window for completed River jobs.
func (r Retention) CompletedJobHorizon() time.Duration {
	if r.CompletedJobs > 0 {
		return r.CompletedJobs
	}
	return CompletedJobRetention
}

// CancelledJobHorizon returns the retention window for cancelled River jobs.
func (r Retention) CancelledJobHorizon() time.Duration {
	if r.CancelledJobs > 0 {
		return r.CancelledJobs
	}
	return CancelledJobRetention
}

// FailedJobHorizon returns the retention window for failed River jobs.
func (r Retention) FailedJobHorizon() time.Duration {
	if r.FailedJobs > 0 {
		return r.FailedJobs
	}
	return FailedJobRetention
}

// ChangeLogMinAgeHorizon returns how old a change-log row must be before pruning.
func (r Retention) ChangeLogMinAgeHorizon() time.Duration {
	if r.ChangeLogAge > 0 {
		return r.ChangeLogAge
	}
	return ChangeLogMinAge
}

// ChangeLogNewestKept returns how many newest rows must remain (PLT-070).
func (r Retention) ChangeLogNewestKept() int {
	if r.ChangeLogKeep > 0 {
		return r.ChangeLogKeep
	}
	return ChangeLogKeepNewest
}
