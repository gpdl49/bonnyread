// Package metrics holds the Prometheus registries behind /metrics (process
// metrics, PLT-096) and /metrics/cluster (database-derived gauges, PLT-097),
// and writes the text exposition with secret values scrubbed (PLT-125).
//
// The HTTP handlers live in internal/api, so both endpoints go through
// the contract pipeline: request validation, authentication, the
// x-permission authoriser (metrics:read, PLT-099) and request metrics.
package metrics

import (
	"io"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"

	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
)

// ContentType is the Prometheus text exposition format 0.0.4.
const ContentType = string(expfmt.FmtText)

// Process is this process's registry: Go runtime, process and HTTP metrics.
type Process struct {
	registry                    *prometheus.Registry
	scrape                      atomic.Pointer[prometheus.Gatherer]
	requests                    *prometheus.CounterVec
	duration                    *prometheus.HistogramVec
	evaluationRejections        *prometheus.CounterVec
	evaluationSelectionFallback prometheus.Counter
	irc                         ircMetrics
	profiles                    profileMetrics
}

// NewProcess builds a registry with Go runtime and process collectors and the
// HTTP request metrics.
func NewProcess() *Process {
	p := &Process{
		registry: prometheus.NewRegistry(),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "bonnyread_http_requests_total",
			Help: "HTTP API requests by OpenAPI route template, method and status class.",
		}, []string{"route", "method", "status_class"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "bonnyread_http_request_duration_seconds",
			Help:    "HTTP API request latency by OpenAPI route template and method.",
			Buckets: prometheus.DefBuckets,
		}, []string{"route", "method"}),
	}
	p.registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		p.requests, p.duration,
	)
	series.Register(p.registry)
	registerRegexMetrics(p.registry)
	p.evaluationRejections, p.evaluationSelectionFallback = registerEvaluationMetrics(p.registry)
	registerHousekeepingMetrics(p.registry)
	registerMetadataMetrics(p.registry)
	p.irc = registerIRCMetrics(p.registry)
	p.profiles = registerProfileMetrics(p.registry)
	return p
}

// Default is the process-wide registry the HTTP API records into and serves.
var Default = func() *Process {
	p := NewProcess()
	p.registry.MustRegister(eventLogLag)
	return p
}()

// Collector exposes the existing process registry for explicit composition.
func (p *Process) Collector() prometheus.Collector { return p.registry }

// SetGatherer switches the scrape path to the composed registry without
// replacing the process-wide instruments used by existing callers.
func (p *Process) SetGatherer(gatherer prometheus.Gatherer) { p.scrape.Store(&gatherer) }

// ObserveHTTP records one request. route must be a route template from the
// API contract, never a raw path, so the label set stays bounded (PLT-098).
func (p *Process) ObserveHTTP(route, method string, status int, elapsed time.Duration) {
	p.requests.WithLabelValues(route, method, statusClass(status)).Inc()
	p.duration.WithLabelValues(route, method).Observe(elapsed.Seconds())
}

// Gather returns the current metric families.
func (p *Process) Gather() ([]*dto.MetricFamily, error) {
	if gatherer := p.scrape.Load(); gatherer != nil {
		return (*gatherer).Gather()
	}
	return p.registry.Gather()
}

func statusClass(status int) string {
	if status < 100 || status > 599 {
		return "unknown"
	}
	return strconv.Itoa(status/100) + "xx"
}

// WriteText writes families in the text exposition format after replacing
// any redaction-set value in label values and help text. Labels come from
// bounded sets, so this is a second line of defence, not the primary one.
func WriteText(w io.Writer, families []*dto.MetricFamily, redactor *Redactor) error {
	for _, family := range families {
		if redactor != nil {
			family = redactor.family(family)
		}
		if _, err := expfmt.MetricFamilyToText(w, family); err != nil {
			return err
		}
	}
	return nil
}
