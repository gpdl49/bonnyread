// Package telemetry owns Bonnyread's opt-in distributed tracing.
package telemetry

import (
	"context"
	"errors"
	"os"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

type tracing struct {
	tracer trace.Tracer
}

var active atomic.Pointer[tracing]
var noopSpan trace.Span = noop.Span{}

// Enabled lets callers bypass all span and attribute work when tracing is off.
func Enabled() bool { return active.Load() != nil }

// UseProvider installs a provider and returns a function that restores the
// previous one. Configure installs the production provider during startup.
func UseProvider(provider trace.TracerProvider) func() {
	current := &tracing{tracer: provider.Tracer("bonnyread")}
	previous := active.Swap(current)
	return func() { active.CompareAndSwap(current, previous) }
}

// Start starts a Bonnyread span. The no-op path preserves ctx as-is.
func Start(ctx context.Context, name string, options ...trace.SpanStartOption) (context.Context, trace.Span) {
	if current := active.Load(); current != nil {
		return current.tracer.Start(ctx, name, options...)
	}
	return ctx, noopSpan
}

// Configure enables tracing when an OTLP trace or shared exporter setting is
// present. The selected exporter reads the standard transport settings.
func Configure(ctx context.Context) (shutdown func(context.Context) error, err error) {
	if !exportConfigured() {
		return func(context.Context) error { return nil }, nil
	}
	protocol := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL")
	if protocol == "" {
		protocol = os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
	}
	var exporter sdktrace.SpanExporter
	switch protocol {
	case "", "http/protobuf":
		exporter, err = otlptracehttp.New(ctx)
	case "grpc":
		exporter, err = otlptracegrpc.New(ctx)
	default:
		return nil, errors.New("OTLP trace protocol must be http/protobuf or grpc")
	}
	if err != nil {
		return nil, errors.New("initialize OTLP trace exporter")
	}

	res, err := resource.Merge(resource.NewSchemaless(attribute.String("service.name", "bonnyread")), resource.Environment())
	if err != nil {
		_ = exporter.Shutdown(ctx)
		return nil, errors.New("initialize OpenTelemetry resource")
	}
	provider := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(exporter))
	restore := UseProvider(provider)
	return func(ctx context.Context) error {
		defer restore()
		return provider.Shutdown(ctx)
	}, nil
}

func exportConfigured() bool {
	for _, suffix := range []string{"ENDPOINT", "PROTOCOL", "HEADERS", "TIMEOUT", "COMPRESSION", "INSECURE", "CERTIFICATE", "CLIENT_CERTIFICATE", "CLIENT_KEY"} {
		if os.Getenv("OTEL_EXPORTER_OTLP_TRACES_"+suffix) != "" || os.Getenv("OTEL_EXPORTER_OTLP_"+suffix) != "" {
			return true
		}
	}
	return false
}

// End finishes a span with a status code while keeping potentially sensitive
// error text out of the trace.
func End(span trace.Span, err error) {
	if err != nil {
		span.SetStatus(codes.Error, "")
	}
	span.End()
}

// PluginCall traces a host-dispatched call. entryPoint must be a static host
// operation name. The context passed to call carries the span for child work.
func PluginCall(ctx context.Context, entryPoint string, call func(context.Context) error) (err error) {
	if !Enabled() {
		return call(ctx)
	}
	ctx, span := Start(ctx, "plugin.call", trace.WithAttributes(attribute.String("plugin.operation", entryPoint)))
	defer func() { End(span, err) }()
	return call(ctx)
}
