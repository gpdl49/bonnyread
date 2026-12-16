package metrics

import "github.com/prometheus/client_golang/prometheus"

var (
	housekeepingTasks  *prometheus.CounterVec
	housekeepingDelete *prometheus.CounterVec
)

func registerHousekeepingMetrics(registry *prometheus.Registry) {
	housekeepingTasks = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_housekeeping_tasks_total",
		Help: "Housekeeping child jobs by task name and outcome.",
	}, []string{"name", "outcome"})
	housekeepingDelete = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_housekeeping_rows_deleted_total",
		Help: "Rows deleted by housekeeping tasks.",
	}, []string{"name"})
	registry.MustRegister(housekeepingTasks, housekeepingDelete)
}

// ObserveHousekeeping records metrics for one child task run.
func ObserveHousekeeping(name, outcome string, deleted int) {
	if housekeepingTasks == nil {
		return
	}
	housekeepingTasks.WithLabelValues(name, outcome).Inc()
	if deleted > 0 {
		housekeepingDelete.WithLabelValues(name).Add(float64(deleted))
	}
}
