package metrics

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpatch"
)

// Profile metrics (07-profiles PRF-109). Pulls are counted by the process
// that ran them (/metrics); the database-derived gauges are part of the
// cluster snapshot (/metrics/cluster, PLT-097). The db label is the profile
// database's short name: it is unique, fixed once linked and set by an
// administrator, so its cardinality is bounded.

type profileMetrics struct {
	pulls    *prometheus.CounterVec
	duration prometheus.Histogram
}

func registerProfileMetrics(registry *prometheus.Registry) profileMetrics {
	m := profileMetrics{
		pulls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bonnyread_profiles_pull_total",
			Help: "Profile database pulls by database and status (applied, no_change, blocked, failed).",
		}, []string{"db", "status"}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "bonnyread_profiles_pull_duration_seconds",
			Help:    "Duration of profile database pulls.",
			Buckets: []float64{0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600},
		}),
	}
	registry.MustRegister(m.pulls, m.duration)
	return m
}

// ObserveProfilePull records one pull of a profile database.
func (p *Process) ObserveProfilePull(db, status string, elapsed time.Duration) {
	p.profiles.pulls.WithLabelValues(db, status).Inc()
	p.profiles.duration.Observe(elapsed.Seconds())
}

// ProfileDatabaseCounts are the gauges of one profile database.
type ProfileDatabaseCounts struct {
	ConflictsPending int
	DetachedEntities int
	// UpdateAvailable is set when the last seen branch head is not the pin.
	UpdateAvailable bool
}

// regexCompileProblem is the problem code a pull records for a pattern that
// does not compile (PRF-101).
const regexCompileProblem = "pattern_compile"

// loadProfiles reads the profile gauges into s.
func loadProfiles(ctx context.Context, catalog *ent.Client, s *Snapshot) error {
	databases, err := catalog.PcdDatabase.Query().All(ctx)
	if err != nil {
		return err
	}
	s.ProfileDatabases = make(map[string]ProfileDatabaseCounts, len(databases))
	for _, db := range databases {
		var counts ProfileDatabaseCounts
		if counts.ConflictsPending, err = catalog.PcdPatch.Query().Where(pcdpatch.StateEQ(pcdpatch.StatePending),
			pcdpatch.HasEntityWith(pcdentity.DatabaseID(db.ID))).Count(ctx); err != nil {
			return err
		}
		if counts.DetachedEntities, err = catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(db.ID),
			pcdentity.OriginEQ(pcdentity.OriginDetached)).Count(ctx); err != nil {
			return err
		}
		counts.UpdateAvailable = db.RemoteHead != nil && *db.RemoteHead != "" &&
			(db.PinnedCommit == nil || *db.PinnedCommit != *db.RemoteHead)
		s.ProfileDatabases[db.ShortName] = counts
	}
	// An upstream entity that upstream no longer has is a tombstone.
	regexes, err := catalog.PcdEntity.Query().Where(pcdentity.KindEQ(pcdentity.KindRegex),
		pcdentity.Or(pcdentity.OriginNEQ(pcdentity.OriginUpstream), pcdentity.UpstreamPresent(true))).
		Select(pcdentity.FieldProblems).All(ctx)
	if err != nil {
		return err
	}
	for _, row := range regexes {
		for _, problem := range row.Problems {
			if problem.Code == regexCompileProblem {
				s.RegexCompileErrors++
				break
			}
		}
	}
	return nil
}
