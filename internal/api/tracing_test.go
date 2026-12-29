package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
)

func TestServerTrace(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer provider.Shutdown(context.Background())
	defer telemetry.UseProvider(provider)()

	var handlerSpan trace.SpanContext
	handler := handlerFor(t, &fakeBackend{execute: func(ctx context.Context, _ Call) (Reply, error) {
		handlerSpan = trace.SpanContextFromContext(ctx)
		return Reply{Status: 200, Body: []byte(`{}`)}, nil
	}})
	req := request(http.MethodGet, "/api/v1/searches/"+searchID+"/results?indexerId=query-secret", "")
	req.Header.Set("Traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	req.Header.Set("Tracestate", "foo=state-secret")
	req.Header.Set("Baggage", "foo=baggage-secret")
	if w := serve(handler, req); w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}

	spans := exporter.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("exported %d spans, want 1", len(spans))
	}
	span := spans[0]
	if span.Name != "listSearchResults" || span.SpanKind != trace.SpanKindServer ||
		!span.SpanContext.Equal(handlerSpan) || !span.Parent.IsRemote() ||
		span.Parent.SpanID().String() != "00f067aa0ba902b7" || span.Parent.TraceState().Len() != 0 {
		t.Fatalf("unexpected server span: %+v", span)
	}
	want := map[string]any{
		"http.request.method":       http.MethodGet,
		"http.route":                "/api/v1/searches/{searchId}/results",
		"http.response.status_code": int64(http.StatusOK),
	}
	for _, attr := range span.Attributes {
		if attr.Value.AsInterface() != want[string(attr.Key)] {
			t.Errorf("unexpected attribute %v", attr)
		}
		delete(want, string(attr.Key))
	}
	if len(want) != 0 {
		t.Errorf("missing attributes %v", want)
	}
	for _, secret := range []string{searchID, "query-secret", "session-token", "state-secret", "baggage-secret"} {
		if strings.Contains(fmt.Sprint(span.Attributes, span.Events), secret) {
			t.Error("server trace disclosed request data")
		}
	}
}

func BenchmarkHTTPRequestTracing(b *testing.B) {
	handler, err := New(&fakeBackend{}, testOrigin)
	if err != nil {
		b.Fatal(err)
	}
	// One OpenAPI request per iteration with identical validation, routing,
	// and response recording. The enabled case includes SDK span processing
	// without collector latency or a growing in-memory export buffer.
	for _, enabled := range []bool{false, true} {
		name := "off"
		if enabled {
			name = "on"
		}
		b.Run(name, func(b *testing.B) {
			if enabled {
				provider := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithSyncer(tracetest.NewNoopExporter()))
				defer provider.Shutdown(context.Background())
				defer telemetry.UseProvider(provider)()
			}
			req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
			b.ReportAllocs()
			for b.Loop() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, req)
				if response.Code != http.StatusNoContent {
					b.Fatalf("status %d", response.Code)
				}
			}
		})
	}
}
