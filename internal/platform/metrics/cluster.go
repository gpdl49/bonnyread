package metrics

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/definitionfeed"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
)

// ClusterTTL is how long /metrics/cluster reuses one snapshot (PLT-097).
const ClusterTTL = 30 * time.Second

// NewCluster prepares the cluster gauges with the node's live budget source.
func NewCluster(db *store.Store, queues []string, budgets func(context.Context) (map[BudgetKey]int, error)) *Cluster {
	return &Cluster{
		Queues: queues,
		Load: func(ctx context.Context) (Snapshot, error) {
			snapshot, err := LoadSnapshot(ctx, db.Catalog, db.State.DB, time.Now())
			if err != nil {
				return snapshot, err
			}
			snapshot.Budgets, err = budgets(ctx)
			return snapshot, err
		},
	}
}

// Snapshot is one reading of the database-derived gauges.
type Snapshot struct {
	Movies     int
	MediaFiles int
	// Downloads counts downloads by phase.
	Downloads map[string]int
	// Jobs counts River jobs by queue and state.
	Jobs map[JobKey]int
	// OldestAvailable is the age of the oldest available job by queue.
	OldestAvailable map[string]time.Duration
	// HealthIssues counts unresolved issues by check and severity.
	HealthIssues map[HealthKey]int
	// DefinitionSets is the active commit of each definition feed.
	DefinitionSets map[string]string
	// ProfileDatabases holds the profile gauges by database short name.
	ProfileDatabases map[string]ProfileDatabaseCounts
	// RegexCompileErrors counts regex entities whose pattern does not compile.
	RegexCompileErrors int
	// NodesLive counts nodes with a recent heartbeat (PLT-025).
	NodesLive int
	// RSSLag is the time since each RSS-enabled indexer's last successful
	// poll (ACQ-161). Indexers that never polled successfully are absent.
	RSSLag map[string]time.Duration
	// Budgets is how many more requests each indexer's budget admits by
	// class (ACQ-070). The caller fills it; a class without a limit is absent.
	Budgets map[BudgetKey]int
}

type BudgetKey struct{ Indexer, Class string }

type JobKey struct{ Queue, State string }

type HealthKey struct{ Check, Severity string }

// JobStates are River's job states; each queue reports all of them.
var JobStates = []string{"available", "cancelled", "completed", "discarded", "pending", "retryable", "running", "scheduled"}

var downloadPhases = []download.Phase{
	download.PhaseSubmitting, download.PhaseSubmissionUnknown, download.PhaseDownloading, download.PhaseDuplicateHeld,
	download.PhaseExtracting, download.PhaseProcessing, download.PhaseImportBlocked, download.PhaseImporting,
	download.PhaseImported, download.PhaseFailed, download.PhaseAbandoned,
}

var healthSeverities = []string{"info", "warning", "error"}

// Cluster serves cached database gauges. Load reads a fresh snapshot.
type Cluster struct {
	Load func(context.Context) (Snapshot, error)
	// Checks are the registered health check IDs, so every check reports a
	// zero series per severity.
	Checks []string
	// Queues always report, even without jobs.
	Queues []string
	TTL    time.Duration
	Now    func() time.Time

	gatherer prometheus.Gatherer
	scrape   atomic.Pointer[prometheus.Registry]
	mu       sync.Mutex
	families []*dto.MetricFamily
	expires  time.Time
}

// Gather returns the cached families, reloading after the TTL. Loads are
// serialised so concurrent scrapes cost one set of queries.
func (c *Cluster) Gather(ctx context.Context) ([]*dto.MetricFamily, error) {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	ttl := c.TTL
	if ttl == 0 {
		ttl = ClusterTTL
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.families != nil && now().Before(c.expires) {
		return c.families, nil
	}
	snapshot, err := c.Load(ctx)
	if err != nil {
		return nil, err
	}
	families, err := c.render(snapshot)
	if err != nil {
		return nil, err
	}
	c.families, c.expires = families, now().Add(ttl)
	return families, nil
}

// Collector exposes the existing cluster gauge set for explicit composition.
func (c *Cluster) Collector() prometheus.Collector { return clusterCollector{cluster: c} }

// SetGatherer is called before serving scrapes.
func (c *Cluster) SetGatherer(gatherer prometheus.Gatherer) { c.gatherer = gatherer }

type clusterCollector struct{ cluster *Cluster }

func (c clusterCollector) Describe(ch chan<- *prometheus.Desc) {
	c.cluster.collectors(Snapshot{}).Describe(ch)
}

func (c clusterCollector) Collect(ch chan<- prometheus.Metric) {
	if scrape := c.cluster.scrape.Load(); scrape != nil {
		scrape.Collect(ch)
	}
}

func (c *Cluster) render(s Snapshot) ([]*dto.MetricFamily, error) {
	source := c.collectors(s)
	if c.gatherer == nil {
		return source.Gather()
	}
	c.scrape.Store(source)
	defer c.scrape.Store(nil)
	return c.gatherer.Gather()
}

func (c *Cluster) collectors(s Snapshot) *prometheus.Registry {
	registry := prometheus.NewRegistry()
	gauge := func(name, help string, labels ...string) *prometheus.GaugeVec {
		vec := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: name, Help: help}, labels)
		registry.MustRegister(vec)
		return vec
	}
	gauge("bonnyread_movies", "Movies in the library.").WithLabelValues().Set(float64(s.Movies))
	gauge("bonnyread_media_files", "Media files registered in the library.").WithLabelValues().Set(float64(s.MediaFiles))
	downloads := gauge("bonnyread_downloads", "Downloads by phase.", "phase")
	for _, phase := range downloadPhases {
		downloads.WithLabelValues(string(phase)).Set(float64(s.Downloads[string(phase)]))
	}
	queues := map[string]bool{}
	for _, queue := range c.Queues {
		queues[queue] = true
	}
	for key := range s.Jobs {
		queues[key.Queue] = true
	}
	jobs := gauge("bonnyread_jobs", "River jobs by queue and state.", "queue", "state")
	oldest := gauge("bonnyread_jobs_oldest_available_seconds", "Age of the oldest available job by queue.", "queue")
	for queue := range queues {
		for _, state := range JobStates {
			jobs.WithLabelValues(queue, state).Set(float64(s.Jobs[JobKey{queue, state}]))
		}
		oldest.WithLabelValues(queue).Set(s.OldestAvailable[queue].Seconds())
	}
	issues := gauge("bonnyread_health_issues", "Unresolved health issues by check and severity.", "check", "severity")
	checks := map[string]bool{}
	for _, check := range c.Checks {
		checks[check] = true
	}
	for key := range s.HealthIssues {
		checks[key.Check] = true
	}
	for check := range checks {
		for _, severity := range healthSeverities {
			issues.WithLabelValues(check, severity).Set(float64(s.HealthIssues[HealthKey{check, severity}]))
		}
	}
	definitionSets := gauge("bonnyread_acquisition_definition_set_info", "Active definition set of each feed.", "feed", "commit")
	for feed, commit := range s.DefinitionSets {
		definitionSets.WithLabelValues(feed, commit).Set(1)
	}
	conflicts := gauge("bonnyread_profiles_conflicts_pending", "Profile patches with a pending conflict by database.", "db")
	detached := gauge("bonnyread_profiles_detached_entities", "Profile entities kept after upstream removed them, by database.", "db")
	updates := gauge("bonnyread_profiles_update_available", "1 when a profile database has an upstream commit it has not applied.", "db")
	for db, counts := range s.ProfileDatabases {
		conflicts.WithLabelValues(db).Set(float64(counts.ConflictsPending))
		detached.WithLabelValues(db).Set(float64(counts.DetachedEntities))
		available := 0.0
		if counts.UpdateAvailable {
			available = 1
		}
		updates.WithLabelValues(db).Set(available)
	}
	gauge("bonnyread_profiles_regex_compile_errors", "Regex entities whose pattern does not compile.").
		WithLabelValues().Set(float64(s.RegexCompileErrors))
	gauge("bonnyread_nodes_live", "Nodes with a heartbeat in the last 30 s (PLT-097).").WithLabelValues().Set(float64(s.NodesLive))
	lag := gauge("bonnyread_acquisition_rss_lag_seconds", "Time since each RSS indexer's last successful poll (ACQ-161).", "indexer")
	for indexer, age := range s.RSSLag {
		lag.WithLabelValues(indexer).Set(age.Seconds())
	}
	budget := gauge("bonnyread_acquisition_budget_remaining", "Requests each indexer's budget still admits by class (ACQ-070).", "indexer", "class")
	for key, remaining := range s.Budgets {
		budget.WithLabelValues(key.Indexer, key.Class).Set(float64(remaining))
	}
	return registry
}

// LoadSnapshot reads the gauges from the catalog and River's job table.
func LoadSnapshot(ctx context.Context, catalog *ent.Client, db *sql.DB, now time.Time) (Snapshot, error) {
	s := Snapshot{
		Downloads: map[string]int{}, Jobs: map[JobKey]int{},
		OldestAvailable: map[string]time.Duration{}, HealthIssues: map[HealthKey]int{},
	}
	var err error
	if s.Movies, err = store.MovieCount(ctx, catalog); err != nil {
		return s, err
	}
	if s.MediaFiles, err = catalog.CatalogFile.Query().Count(ctx); err != nil {
		return s, err
	}
	var phases []struct {
		Phase string `json:"phase"`
		Count int    `json:"count"`
	}
	if err := catalog.Download.Query().GroupBy(download.FieldPhase).Aggregate(ent.Count()).Scan(ctx, &phases); err != nil {
		return s, err
	}
	for _, row := range phases {
		s.Downloads[row.Phase] = row.Count
	}
	var issues []struct {
		Check    string `json:"check_id"`
		Severity string `json:"severity"`
		Count    int    `json:"count"`
	}
	if err := catalog.HealthIssue.Query().Where(healthissue.ResolvedAtIsNil()).
		GroupBy(healthissue.FieldCheckID, healthissue.FieldSeverity).Aggregate(ent.Count()).Scan(ctx, &issues); err != nil {
		return s, err
	}
	for _, row := range issues {
		s.HealthIssues[HealthKey{row.Check, row.Severity}] = row.Count
	}
	feeds, err := catalog.DefinitionFeed.Query().Where(definitionfeed.ActiveSetIDNotNil()).WithActiveSet().All(ctx)
	if err != nil {
		return s, err
	}
	s.DefinitionSets = map[string]string{}
	for _, row := range feeds {
		s.DefinitionSets[row.ID] = row.Edges.ActiveSet.Commit
	}
	if err := loadProfiles(ctx, catalog, &s); err != nil {
		return s, err
	}
	live, err := node.Live(ctx, db)
	if err != nil {
		return s, err
	}
	s.NodesLive = len(live)
	indexers, err := catalog.Indexer.Query().Where(indexer.EnableRss(true)).WithState().All(ctx)
	if err != nil {
		return s, err
	}
	s.RSSLag = map[string]time.Duration{}
	for _, row := range indexers {
		if row.Edges.State == nil {
			continue
		}
		if last := row.Edges.State.Facets["rss"].LastSuccess; !last.IsZero() {
			s.RSSLag[row.ID] = max(now.Sub(last), 0).Round(time.Millisecond)
		}
	}
	// River stores timestamps as text in more than one layout; julianday()
	// reads them all.
	query := `SELECT queue, state, count(*),
		(julianday(?) - min(CASE WHEN state = 'available' THEN julianday(scheduled_at) END)) * 86400
		FROM river_job GROUP BY queue, state`
	var at any = now.UTC().Format("2006-01-02T15:04:05.000Z")
	if store.IsPostgresDB(db) {
		query = `SELECT queue, state, count(*),
			extract(epoch FROM ($1::timestamptz - min(scheduled_at) FILTER (WHERE state = 'available')))
			FROM river_job GROUP BY queue, state`
		at = now
	}
	rows, err := db.QueryContext(ctx, query, at)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var queue, state string
		var count int
		var age sql.NullFloat64
		if err := rows.Scan(&queue, &state, &count, &age); err != nil {
			return s, err
		}
		s.Jobs[JobKey{queue, state}] = count
		if age.Valid && age.Float64 > 0 {
			s.OldestAvailable[queue] = time.Duration(age.Float64 * float64(time.Second)).Round(time.Millisecond)
		}
	}
	return s, rows.Err()
}
