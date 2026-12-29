package telemetry

import (
	"context"
	"net/http"

	"go.opentelemetry.io/otel/propagation"
)

// Only traceparent crosses trust boundaries. Tracestate and baggage carry
// arbitrary values from upstream services.
var traceContext propagation.TraceContext

// ExtractParent reads the W3C traceparent header.
func ExtractParent(ctx context.Context, parent string) context.Context {
	return traceContext.Extract(ctx, propagation.MapCarrier{"traceparent": parent})
}

// InjectParent writes the current span's W3C traceparent header.
func InjectParent(ctx context.Context, header http.Header) {
	if parent := traceParent(ctx); parent != "" {
		header.Set("Traceparent", parent)
	}
}

func traceParent(ctx context.Context) string {
	carrier := propagation.MapCarrier{}
	traceContext.Inject(ctx, carrier)
	return carrier.Get("traceparent")
}
