// Package metrics exposes Prometheus handlers for first-live (PLT-096/097).
package metrics

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const sessionCookie = "bonnyread_session"

var (
	reqTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "bonnyread_http_requests_total",
		Help: "HTTP requests handled by Bonnyread.",
	}, []string{"route", "method", "status_class"})
	reqDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "bonnyread_http_request_duration_seconds",
		Help:    "HTTP request latency in seconds.",
		Buckets: prometheus.DefBuckets,
	}, []string{"route", "method"})
)

func init() {
	prometheus.MustRegister(reqTotal, reqDuration)
}

// Instrument records request counts and latency by OpenAPI operation id.
func Instrument(operation, method string, status int, elapsed time.Duration) {
	route := operation
	if route == "" {
		route = "unknown"
	}
	class := statusClass(status)
	reqTotal.WithLabelValues(route, method, class).Inc()
	reqDuration.WithLabelValues(route, method).Observe(elapsed.Seconds())
}

func statusClass(status int) string {
	switch {
	case status >= 500:
		return "5xx"
	case status >= 400:
		return "4xx"
	case status >= 300:
		return "3xx"
	case status >= 200:
		return "2xx"
	default:
		return "other"
	}
}

// Authorizer validates metrics:read for sessions (PLT-099).
type Authorizer interface {
	AuthorizeMetrics(context.Context, string) error
}

// Handler serves /metrics and /metrics/cluster with permission checks.
type Handler struct {
	auth     Authorizer
	cluster  http.Handler
	registry prometheus.Gatherer
}

func NewHandler(auth Authorizer, cluster http.Handler, registry prometheus.Gatherer) *Handler {
	if registry == nil {
		registry = prometheus.DefaultGatherer
	}
	return &Handler{auth: auth, cluster: cluster, registry: registry}
}

func (handler *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := sessionToken(r)
	if err := handler.auth.AuthorizeMetrics(r.Context(), token); err != nil {
		writeAuthProblem(w, err)
		return
	}
	switch r.URL.Path {
	case "/metrics":
		inner := promhttp.HandlerFor(handler.registry, promhttp.HandlerOpts{})
		writeScrubbed(w, inner, r)
	case "/metrics/cluster":
		writeScrubbed(w, handler.cluster, r)
	default:
		http.NotFound(w, r)
	}
}

func writeScrubbed(w http.ResponseWriter, inner http.Handler, r *http.Request) {
	recorder := httptestRecorder{header: make(http.Header)}
	inner.ServeHTTP(&recorder, r)
	for key, values := range recorder.header {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	status := recorder.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(redactSecrets(string(recorder.body))))
}

type httptestRecorder struct {
	header http.Header
	body   []byte
	status int
}

func (recorder *httptestRecorder) Header() http.Header { return recorder.header }

func (recorder *httptestRecorder) Write(p []byte) (int, error) {
	recorder.body = append(recorder.body, p...)
	return len(p), nil
}

func (recorder *httptestRecorder) WriteHeader(status int) {
	if recorder.status == 0 {
		recorder.status = status
	}
}

var (
	cookiePattern  = regexp.MustCompile(`(?i)(bonnyread_session|session|apikey|api_key|token)=([^;\s]+)`)
	bearerPattern  = regexp.MustCompile(`(?i)Bearer\s+[^\s]+`)
	secretLabel    = regexp.MustCompile(`(?i)(password|secret|token|api_key|apikey|cookie)="[^"]*"`)
	brkKeyPattern  = regexp.MustCompile(`\bbr[kd]_[A-Za-z0-9_-]+\b`)
)

func redactSecrets(value string) string {
	value = cookiePattern.ReplaceAllString(value, `$1="[REDACTED]"`)
	value = bearerPattern.ReplaceAllString(value, `Bearer [REDACTED]`)
	value = secretLabel.ReplaceAllString(value, `$1="[REDACTED]"`)
	value = brkKeyPattern.ReplaceAllString(value, `[REDACTED]`)
	return value
}

func sessionToken(r *http.Request) string {
	cookies := r.CookiesNamed(sessionCookie)
	if len(cookies) == 1 {
		return cookies[0].Value
	}
	return ""
}

// PermissionError is returned when metrics or health access is denied.
type PermissionError struct {
	Status int
	Code   string
	Detail string
}

func (problem PermissionError) Error() string { return problem.Code }

func AuthDenied(status int, code, detail string) error {
	return PermissionError{Status: status, Code: code, Detail: detail}
}

func writeAuthProblem(w http.ResponseWriter, err error) {
	status := http.StatusUnauthorized
	code := "unauthenticated"
	detail := "A valid session is required."
	var problem PermissionError
	if errors.As(err, &problem) {
		status = problem.Status
		code = problem.Code
		detail = problem.Detail
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"type":"https://bonnyread.dev/problems/` + code + `","title":"` + http.StatusText(status) + `","status":` + itoa(status) + `,"detail":"` + detail + `","code":"` + code + `"}`))
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	buf := make([]byte, 0, 12)
	for value > 0 {
		buf = append(buf, byte('0'+value%10))
		value /= 10
	}
	if negative {
		buf = append(buf, '-')
	}
	for i, j := 0, len(buf)-1; i < j; i, j = i+1, j-1 {
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf)
}

// ClusterCollector serves database-derived gauges cached for 30s (PLT-097).
type ClusterCollector struct {
	Snapshot func(context.Context) (string, error)
	ttl      time.Duration

	mu      sync.Mutex
	cached  string
	expires time.Time
}

func (collector *ClusterCollector) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := collector.body(r.Context())
		if err != nil {
			http.Error(w, "metrics unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(body))
	})
}

func (collector *ClusterCollector) body(ctx context.Context) (string, error) {
	if collector.ttl == 0 {
		collector.ttl = 30 * time.Second
	}
	now := time.Now()
	collector.mu.Lock()
	defer collector.mu.Unlock()
	if collector.cached != "" && now.Before(collector.expires) {
		return collector.cached, nil
	}
	raw, err := collector.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	collector.cached = redactSecrets(raw)
	collector.expires = now.Add(collector.ttl)
	return collector.cached, nil
}

// FormatGauges renders bonnyread_-prefixed gauges from name/value pairs.
func FormatGauges(lines []string) string {
	return strings.TrimSpace(strings.Join(lines, "\n")) + "\n"
}