// Package series holds the process metric families that packages below
// internal/platform/metrics record into: jobs, leases, SSE, the LISTEN connection,
// rate limits and plug-ins (PLT-096). It imports nothing from Bonnyread, so
// any package can record without an import cycle; internal/platform/metrics registers
// the families on the /metrics registry.
//
// Every label comes from a bounded set (PLT-098): job kinds and queues are
// compiled in, lease names and rate keys name admin-configured objects, and
// plug-in labels are installed plug-in IDs and host-chosen export names.
package series

import (
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	jobsExecuted = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_jobs_executed_total",
		Help: "Job executions on this node by kind, queue and outcome (completed, failed, cancelled, snoozed).",
	}, []string{"kind", "queue", "outcome"})
	jobDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "bonnyread_job_duration_seconds",
		Help:    "Job execution time on this node by kind.",
		Buckets: []float64{.005, .025, .1, .25, 1, 2.5, 10, 30, 60, 300, 900},
	}, []string{"kind"})
	jobAbandoned = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "bonnyread_job_abandoned_total",
		Help: "Jobs on this node that returned more than 30 s after their timeout (PLT-094 platform.job_abandoned).",
	})
	workersBusy = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "bonnyread_worker_pool_busy",
		Help: "Workers running a job on this node by queue.",
	}, []string{"queue"})
	workersSize = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "bonnyread_worker_pool_size",
		Help: "Worker slots on this node by queue.",
	}, []string{"queue"})
	workersUtilisation = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "bonnyread_worker_pool_utilisation",
		Help: "Busy workers divided by worker slots on this node by queue (0 to 1).",
	}, []string{"queue"})

	leaseHeld = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "bonnyread_lease_held",
		Help: "1 while this node holds the named lease.",
	}, []string{"name"})

	sseConnections = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "bonnyread_sse_connections",
		Help: "Open server-sent event streams on this node.",
	})

	listenReconnects = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "bonnyread_listen_reconnects_total",
		Help: "Times this node's PostgreSQL LISTEN connection was lost and reopened.",
	})

	rateWaits = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_ratelimit_waits_total",
		Help: "Rate-limited acquisitions that had to wait for a slot, by rate key.",
	}, []string{"key"})
	rateWaitSeconds = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_ratelimit_wait_seconds_total",
		Help: "Time spent waiting for rate-limit slots, by rate key.",
	}, []string{"key"})
	rateDenials = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_ratelimit_denials_total",
		Help: "Rate-limited acquisitions refused, by rate key and reason (budget, cooldown, deadline).",
	}, []string{"key", "reason"})

	pluginCalls = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_plugin_calls_total",
		Help: "Plug-in export calls by plug-in, export and outcome (ok, guest_error, trap, timeout, error).",
	}, []string{"plugin", "export", "outcome"})
	pluginTraps = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_plugin_traps_total",
		Help: "Plug-in calls that trapped and discarded the instance, by plug-in.",
	}, []string{"plugin"})
	pluginDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "bonnyread_plugin_call_duration_seconds",
		Help:    "Plug-in export call time by plug-in and export.",
		Buckets: []float64{.0005, .001, .005, .01, .05, .1, .5, 1, 5, 30},
	}, []string{"plugin", "export"})
)

// Collectors are the families of this package, for registration.
func Collectors() []prometheus.Collector {
	return []prometheus.Collector{
		jobsExecuted, jobDuration, jobAbandoned, workersBusy, workersSize, workersUtilisation,
		leaseHeld, sseConnections, listenReconnects,
		rateWaits, rateWaitSeconds, rateDenials,
		pluginCalls, pluginTraps, pluginDuration,
	}
}

// Register adds the families to a registry. A family can be registered on
// several registries.
func Register(registry prometheus.Registerer) {
	registry.MustRegister(Collectors()...)
	registry.MustRegister(areaCollectors()...)
}

// Job outcomes.
const (
	JobCompleted = "completed"
	JobFailed    = "failed"
	JobCancelled = "cancelled"
	JobSnoozed   = "snoozed"
)

// abandonGrace is how long past its timeout a job may run before it counts
// as abandoned (PLT-094).
const abandonGrace = 30 * time.Second

var pool = struct {
	sync.Mutex
	busy, size map[string]int
}{busy: map[string]int{}, size: map[string]int{}}

// SetWorkerPoolSize records the worker slots of a queue on this node.
func SetWorkerPoolSize(queue string, size int) {
	pool.Lock()
	defer pool.Unlock()
	pool.size[queue] = size
	workersSize.WithLabelValues(queue).Set(float64(size))
	updateUtilisation(queue)
}

func updateUtilisation(queue string) {
	busy := pool.busy[queue]
	workersBusy.WithLabelValues(queue).Set(float64(busy))
	if size := pool.size[queue]; size > 0 {
		workersUtilisation.WithLabelValues(queue).Set(float64(busy) / float64(size))
	}
}

// JobStarted marks a worker busy and returns the function that records the
// execution when it ends.
func JobStarted(kind, queue string) func(outcome string) {
	pool.Lock()
	pool.busy[queue]++
	updateUtilisation(queue)
	pool.Unlock()
	started := time.Now()
	return func(outcome string) {
		jobsExecuted.WithLabelValues(kind, queue, outcome).Inc()
		jobDuration.WithLabelValues(kind).Observe(time.Since(started).Seconds())
		pool.Lock()
		pool.busy[queue]--
		updateUtilisation(queue)
		pool.Unlock()
	}
}

// JobEnded counts the job as abandoned when it returned more than 30 s
// after deadline, its timeout. A zero deadline means no timeout.
func JobEnded(deadline, now time.Time) {
	if !deadline.IsZero() && now.After(deadline.Add(abandonGrace)) {
		jobAbandoned.Inc()
	}
}

// LeaseHeld records that this node took or gave up a lease.
func LeaseHeld(name string, held bool) {
	if held {
		leaseHeld.WithLabelValues(name).Set(1)
		return
	}
	leaseHeld.DeleteLabelValues(name)
}

// SSEOpened counts an open event stream and returns its close function.
func SSEOpened() func() {
	sseConnections.Inc()
	var once sync.Once
	return func() { once.Do(sseConnections.Dec) }
}

// ListenReconnect counts one lost LISTEN connection.
func ListenReconnect() { listenReconnects.Inc() }

// RateWaited records a wait for a rate-limit slot.
func RateWaited(key string, wait time.Duration) {
	if wait <= 0 {
		return
	}
	rateWaits.WithLabelValues(key).Inc()
	rateWaitSeconds.WithLabelValues(key).Add(wait.Seconds())
}

// Rate-limit denial reasons.
const (
	DenialBudget   = "budget"
	DenialCooldown = "cooldown"
	DenialDeadline = "deadline"
)

// RateDenied records a refused rate-limited acquisition.
func RateDenied(key, reason string) { rateDenials.WithLabelValues(key, reason).Inc() }

// Plug-in call outcomes.
const (
	PluginOK         = "ok"
	PluginGuestError = "guest_error"
	PluginTrap       = "trap"
	PluginTimeout    = "timeout"
	PluginError      = "error"
)

// PluginCall records one export call. A trap also counts in
// bonnyread_plugin_traps_total.
func PluginCall(plugin, export, outcome string, elapsed time.Duration) {
	pluginCalls.WithLabelValues(plugin, export, outcome).Inc()
	pluginDuration.WithLabelValues(plugin, export).Observe(elapsed.Seconds())
	if outcome == PluginTrap {
		pluginTraps.WithLabelValues(plugin).Inc()
	}
}
