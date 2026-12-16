package httpx

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type Metrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

func NewMetrics() *Metrics {
	labels := []string{"target_type", "target", "status_class"}
	return &Metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bonnyread_outbound_http_requests_total",
			Help: "Outbound HTTP attempts by purpose, configured host and status class.",
		}, labels),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "bonnyread_outbound_http_request_duration_seconds",
			Help: "Outbound HTTP time to response headers by purpose, configured host and status class.",
		}, labels),
	}
}

var DefaultMetrics = NewMetrics()

func (m *Metrics) Register(reg prometheus.Registerer) {
	reg.MustRegister(m.requests, m.duration)
}

func (m *Metrics) observe(purpose, host, status string, elapsed time.Duration) {
	m.requests.WithLabelValues(purpose, host, status).Inc()
	m.duration.WithLabelValues(purpose, host, status).Observe(elapsed.Seconds())
}

// DefaultGatherer exposes the process outbound metrics on the authenticated
// metrics endpoint alongside the existing process collectors.
var DefaultGatherer = func() prometheus.Gatherer {
	registry := prometheus.NewRegistry()
	DefaultMetrics.Register(registry)
	return registry
}()
