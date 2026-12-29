package api

import (
	"bytes"
	"context"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

// HealthBackend lists unresolved health issues for GET /api/v1/health.
type HealthBackend interface {
	ListHealthIssues(context.Context) (gen.HealthIssueList, error)
}

// ClusterMetricsBackend supplies the database-derived gauges for
// GET /metrics/cluster, cached by the backend (PLT-097).
type ClusterMetricsBackend interface {
	ClusterMetrics(context.Context) ([]*dto.MetricFamily, error)
}

func (s *server) ListHealth(ctx context.Context, _ gen.ListHealthRequestObject) (gen.ListHealthResponseObject, error) {
	backend, ok := s.backend.(HealthBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not report health."}
	}
	body, err := backend.ListHealthIssues(ctx)
	if err != nil {
		return nil, err
	}
	if body.Issues == nil {
		body.Issues = []gen.HealthIssue{}
	}
	return gen.ListHealth200JSONResponse(body), nil
}

// GetMetrics serves this process's registry (PLT-096).
func (s *server) GetMetrics(context.Context, gen.GetMetricsRequestObject) (gen.GetMetricsResponseObject, error) {
	families, err := (prometheus.Gatherers{metrics.Default, httpx.DefaultGatherer}).Gather()
	if err != nil {
		return nil, err
	}
	return exposition(families), nil
}

func (s *server) GetClusterMetrics(ctx context.Context, _ gen.GetClusterMetricsRequestObject) (gen.GetClusterMetricsResponseObject, error) {
	backend, ok := s.backend.(ClusterMetricsBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not report cluster metrics."}
	}
	families, err := backend.ClusterMetrics(ctx)
	if err != nil {
		return nil, err
	}
	return exposition(families), nil
}

// exposition writes the Prometheus text format with redaction-set values
// scrubbed (PLT-125). It encodes before writing headers so an encoding
// failure still yields a problem response.
type exposition []*dto.MetricFamily

func (e exposition) write(w http.ResponseWriter) error {
	var body bytes.Buffer
	if err := metrics.WriteText(&body, e, metrics.Secrets); err != nil {
		return err
	}
	w.Header().Set("Content-Type", metrics.ContentType)
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(body.Bytes())
	return err
}

func (e exposition) VisitGetMetricsResponse(w http.ResponseWriter) error        { return e.write(w) }
func (e exposition) VisitGetClusterMetricsResponse(w http.ResponseWriter) error { return e.write(w) }
