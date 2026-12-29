package telemetry

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

func clearOTelEnv(t *testing.T) {
	t.Helper()
	for _, setting := range os.Environ() {
		key, _, _ := strings.Cut(setting, "=")
		if strings.HasPrefix(key, "OTEL_") {
			t.Setenv(key, "")
		}
	}
}

func TestTracingOffByDefault(t *testing.T) {
	clearOTelEnv(t)
	// A metrics or resource setting cannot enable trace export.
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "http://localhost:4318/v1/metrics")
	t.Setenv("OTEL_SERVICE_NAME", "local-test")
	ctx := t.Context()
	shutdown, err := Configure(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer shutdown(ctx)
	spanCtx, span := Start(ctx, "disabled")
	if Enabled() || spanCtx != ctx || span.IsRecording() || span.SpanContext().IsValid() || len(RiverMiddleware()) != 1 {
		t.Fatal("expected the default no-op provider")
	}
	// Job metrics run with tracing off; only the tracing middleware is left out.
	if _, ok := RiverMiddleware()[0].(*riverMetrics); !ok {
		t.Fatal("the job metrics middleware is missing")
	}
	if err := PluginCall(ctx, "plugin.test", func(callCtx context.Context) error {
		if callCtx != ctx {
			t.Error("disabled plug-in tracing replaced the caller context")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestConfigureOTLP(t *testing.T) {
	for _, protocol := range []string{"http/protobuf", "grpc"} {
		t.Run(protocol, func(t *testing.T) {
			clearOTelEnv(t)
			received := make(chan *collector.ExportTraceServiceRequest, 1)
			if protocol == "grpc" {
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				server := grpc.NewServer()
				collector.RegisterTraceServiceServer(server, testCollector{received: received})
				go server.Serve(listener)
				defer server.Stop()
				t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
				t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "grpc")
				t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+listener.Addr().String())
			} else {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/v1/traces" || r.Header.Get("X-Test-Collector") != "configured" {
						t.Errorf("unexpected OTLP HTTP request path or headers")
					}
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Errorf("read OTLP body: %v", err)
						return
					}
					var export collector.ExportTraceServiceRequest
					if err := proto.Unmarshal(body, &export); err != nil {
						t.Errorf("decode OTLP: %v", err)
						return
					}
					received <- &export
					w.Header().Set("Content-Type", "application/x-protobuf")
				}))
				defer server.Close()
				t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", server.URL)
				t.Setenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS", "X-Test-Collector=configured")
			}
			t.Setenv("OTEL_SERVICE_NAME", "bonnyread-test")
			shutdown, err := Configure(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := PluginCall(t.Context(), "manifest.validate", func(context.Context) error { return nil }); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case export := <-received:
				resourceSpans := export.GetResourceSpans()
				if len(resourceSpans) != 1 {
					t.Fatalf("exported %d resources, want 1", len(resourceSpans))
				}
				if attrs := resourceSpans[0].GetResource().GetAttributes(); len(attrs) != 1 ||
					attrs[0].GetKey() != "service.name" || attrs[0].GetValue().GetStringValue() != "bonnyread-test" {
					t.Fatalf("unexpected resource attributes: %v", attrs)
				}
				scopes := resourceSpans[0].GetScopeSpans()
				if len(scopes) != 1 || len(scopes[0].GetSpans()) != 1 || scopes[0].GetSpans()[0].GetName() != "plugin.call" {
					t.Fatalf("unexpected exported plugin span: %v", scopes)
				}
			default:
				t.Fatalf("shutdown did not export a %s span", protocol)
			}
		})
	}
}

type testCollector struct {
	collector.UnimplementedTraceServiceServer
	received chan<- *collector.ExportTraceServiceRequest
}

func (server testCollector) Export(_ context.Context, request *collector.ExportTraceServiceRequest) (*collector.ExportTraceServiceResponse, error) {
	server.received <- request
	return &collector.ExportTraceServiceResponse{}, nil
}
