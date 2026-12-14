package metrics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

type fakeAuth struct {
	err error
}

func (fake fakeAuth) AuthorizeMetrics(context.Context, string) error { return fake.err }

func TestMetricsRequiresPermission(t *testing.T) {
	handler := NewHandler(fakeAuth{err: AuthDenied(401, "unauthenticated", "A valid session is required.")}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}), nil)
	for _, path := range []string{"/metrics", "/metrics/cluster"} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("%s status = %d", path, recorder.Code)
		}
	}
}

func TestMetricsForbidden(t *testing.T) {
	handler := NewHandler(fakeAuth{err: AuthDenied(403, "forbidden", "This action is not permitted.")}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}), nil)
	request := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	request.AddCookie(&http.Cookie{Name: "bonnyread_session", Value: "x"})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d", recorder.Code)
	}
}

func TestInstrumentUsesOperationRouteLabel(t *testing.T) {
	Instrument("listHealth", "GET", 200, 0)
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, family := range families {
		if family.GetName() != "bonnyread_http_requests_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "route" && label.GetValue() == "listHealth" {
					found = true
				}
				if label.GetName() == "route" && label.GetValue() == "/api/v1/health" {
					t.Fatal("raw path used as route label")
				}
			}
		}
	}
	if !found {
		t.Fatal("expected listHealth route label")
	}
}

func TestRedactSecrets(t *testing.T) {
	raw := `bonnyread_http_requests_total{route="login"} 1
session=secret-value token=abc bonnyread_session=deadbeef brk_test_key_123`
	redacted := redactSecrets(raw)
	if strings.Contains(redacted, "secret-value") || strings.Contains(redacted, "deadbeef") || strings.Contains(redacted, "brk_test") {
		t.Fatalf("leaked secret material: %q", redacted)
	}
}