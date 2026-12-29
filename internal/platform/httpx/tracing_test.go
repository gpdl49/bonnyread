package httpx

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

func TestOutboundTracing(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer provider.Shutdown(context.Background())
	defer telemetry.UseProvider(provider)()
	ctx, parent := telemetry.Start(context.Background(), "caller")
	defer parent.End()

	type receivedHeaders struct{ traceparent, tracestate, baggage string }
	headers := make(chan receivedHeaders, 1)
	receiver := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- receivedHeaders{r.Header.Get("Traceparent"), r.Header.Get("Tracestate"), r.Header.Get("Baggage")}
		w.WriteHeader(http.StatusNoContent)
	})
	target := httptest.NewServer(receiver)
	defer target.Close()
	other := httptest.NewServer(receiver)
	defer other.Close()

	for _, tc := range []struct {
		name, purpose, origin, destination string
		propagate                          bool
	}{
		{name: "indexer default", purpose: "indexer", destination: target.URL},
		{name: "webhook default", purpose: "webhook", destination: target.URL},
		{name: "opt in", purpose: "indexer", origin: target.URL, destination: target.URL, propagate: true},
		{name: "different origin", purpose: "indexer", origin: target.URL, destination: other.URL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exporter.Reset()
			client, err := New(Policy{Purpose: tc.purpose, Class: AdminConfigured, TracePropagationOrigin: tc.origin})
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdleConnections()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, tc.destination+"/path-api-key?apikey=query-api-key&q=search-secret#fragment-secret", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer auth-secret")
			req.Header.Set("X-API-Key", "header-api-key")
			req.Header.Set("Traceparent", "caller-header")
			req.Header.Set("Tracestate", "vendor=state-secret")
			req.Header["baggage"] = []string{"vendor=baggage-secret"}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()

			spans := exporter.GetSpans()
			if len(spans) != 1 {
				t.Fatalf("exported %d spans, want 1", len(spans))
			}
			span := spans[0]
			if span.Name != "GET" || span.SpanKind != trace.SpanKindClient || !span.Parent.Equal(parent.SpanContext()) {
				t.Fatalf("unexpected outbound span: %+v", span)
			}
			want := map[string]any{
				"http.request.method":       http.MethodGet,
				"http.response.status_code": int64(http.StatusNoContent),
				"url.full":                  tc.destination,
				"bonnyread.target_type":     tc.purpose,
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
			for _, secret := range []string{"path-api-key", "query-api-key", "search-secret", "header-api-key", "auth-secret", "fragment-secret", "state-secret", "baggage-secret"} {
				if strings.Contains(fmt.Sprint(span.Attributes, span.Events), secret) {
					t.Error("outbound trace disclosed request data")
				}
			}
			got := <-headers
			expected := ""
			if tc.propagate {
				expected = "00-" + span.SpanContext.TraceID().String() + "-" + span.SpanContext.SpanID().String() + "-01"
			}
			if got.traceparent != expected || got.tracestate != "" || got.baggage != "" {
				t.Errorf("unexpected propagation: %+v", got)
			}
			if req.Header.Get("Traceparent") != "caller-header" {
				t.Error("Do mutated the caller's request headers")
			}
		})
	}
}
