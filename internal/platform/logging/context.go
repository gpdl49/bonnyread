package logging

import (
	"context"
	"log/slog"

	"go.opentelemetry.io/otel/trace"

	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
)

type contextKey uint8

const (
	requestKey contextKey = iota
	userKey
)

func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestKey, id)
}

func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestKey).(string)
	return id
}

func WithUserID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, userKey, id)
}

func contextAttrs(ctx context.Context, record *slog.Record) {
	if id := RequestID(ctx); id != "" {
		record.AddAttrs(slog.String("request_id", id))
	}
	if id, _ := ctx.Value(userKey).(string); id != "" {
		record.AddAttrs(slog.String("user_id", id))
	}
	if id, kind, attempt, ok := telemetry.JobFromContext(ctx); ok {
		record.AddAttrs(slog.Int64("job_id", id), slog.String("job_kind", kind), slog.Int("attempt", attempt))
	}
	if span := trace.SpanContextFromContext(ctx); span.IsValid() {
		record.AddAttrs(slog.String("trace_id", span.TraceID().String()), slog.String("span_id", span.SpanID().String()))
	}
}
