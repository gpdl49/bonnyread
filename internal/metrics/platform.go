package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

var eventLogLag = prometheus.NewGauge(prometheus.GaugeOpts{
	Name: "bonnyread_event_log_lag_seconds",
	Help: "Age of the oldest committed change-log row that is not yet deliverable (PLT-069).",
})

func init() { Default.registry.MustRegister(eventLogLag) }

// ObserveEventLogLag records the change-log lag sampled by the node's tailer.
func ObserveEventLogLag(lag time.Duration) { eventLogLag.Set(lag.Seconds()) }
