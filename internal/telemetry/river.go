package telemetry

import (
	"context"
	"encoding/json"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// RiverMiddleware persists traceparent on insert and links each work attempt
// to the enqueuing span. Existing metadata and jobs remain readable.
func RiverMiddleware() []rivertype.Middleware {
	if !Enabled() {
		return nil
	}
	return []rivertype.Middleware{&riverTracing{}}
}

type riverTracing struct{ river.MiddlewareDefaults }

func (*riverTracing) InsertMany(ctx context.Context, jobs []*rivertype.JobInsertParams, next func(context.Context) ([]*rivertype.JobInsertResult, error)) ([]*rivertype.JobInsertResult, error) {
	parent := traceParent(ctx)
	if parent == "" {
		return next(ctx)
	}
	encoded, _ := json.Marshal(parent)
	for _, job := range jobs {
		var metadata map[string]json.RawMessage
		if len(job.Metadata) > 0 && json.Unmarshal(job.Metadata, &metadata) != nil {
			// Leave invalid or non-object metadata to River and the caller.
			continue
		}
		if metadata == nil {
			metadata = make(map[string]json.RawMessage)
		}
		metadata["traceparent"] = encoded
		job.Metadata, _ = json.Marshal(metadata)
	}
	return next(ctx)
}

func (*riverTracing) Work(ctx context.Context, job *rivertype.JobRow, next func(context.Context) error) (err error) {
	var metadata struct {
		TraceParent string `json:"traceparent"`
	}
	_ = json.Unmarshal(job.Metadata, &metadata)
	parent := trace.SpanContextFromContext(ExtractParent(context.Background(), metadata.TraceParent))
	options := []trace.SpanStartOption{
		trace.WithNewRoot(),
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			attribute.String("messaging.system", "river"),
			attribute.String("messaging.destination.name", job.Queue),
			attribute.Int("bonnyread.job.attempt", job.Attempt)),
	}
	if parent.IsValid() {
		options = append(options, trace.WithLinks(trace.Link{SpanContext: parent}))
	}
	ctx, span := Start(ctx, "river "+job.Kind, options...)
	defer func() { End(span, err) }()
	return next(ctx)
}
