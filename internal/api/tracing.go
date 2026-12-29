package api

import (
	"context"
	"net/http"

	"github.com/getkin/kin-openapi/routers"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
)

func startRequestSpan(r *http.Request, route *routers.Route) (context.Context, trace.Span) {
	ctx := telemetry.ExtractParent(r.Context(), r.Header.Get("Traceparent"))
	return telemetry.Start(ctx, route.Operation.OperationID, trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(
			attribute.String("http.request.method", route.Method),
			attribute.String("http.route", route.Path),
		))
}

func finishRequestSpan(span trace.Span, recorder *statusRecorder) {
	status := recorder.status
	if status == 0 {
		status = http.StatusOK
	}
	span.SetAttributes(attribute.Int("http.response.status_code", status))
	if status >= 500 {
		span.SetStatus(codes.Error, "")
	}
	span.End()
}
