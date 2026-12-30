package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
)

// RiverMiddleware records job metrics (PLT-096) and, with tracing enabled,
// persists traceparent on insert and links each work attempt to the
// enqueuing span. Existing metadata and jobs remain readable.
func RiverMiddleware() []rivertype.Middleware {
	middleware := []rivertype.Middleware{&riverMetrics{}}
	if Enabled() {
		middleware = append(middleware, &riverTracing{})
	}
	return middleware
}

// riverMetrics records bonnyread_jobs_executed_total, the job duration, busy
// workers and abandoned jobs.
type riverMetrics struct{ river.MiddlewareDefaults }

func (*riverMetrics) Work(ctx context.Context, job *rivertype.JobRow, next func(context.Context) error) (err error) {
	done := series.JobStarted(job.Kind, job.Queue)
	defer func() {
		done(jobOutcome(err))
	}()
	return next(context.WithValue(ctx, riverJobKey{}, riverJob{job.ID, job.Kind, job.Attempt}))
}

type riverJobKey struct{}

type riverJob struct {
	id      int64
	kind    string
	attempt int
}

// JobFromContext returns the executing job's identity and attempt.
func JobFromContext(ctx context.Context) (id int64, kind string, attempt int, ok bool) {
	job, ok := ctx.Value(riverJobKey{}).(riverJob)
	return job.id, job.kind, job.attempt, ok
}

// RiverHooks returns the work-end hook that counts abandoned jobs. River
// applies the job timeout inside the middleware, so only a hook sees it.
func RiverHooks() []rivertype.Hook { return []rivertype.Hook{&riverAbandoned{}} }

type riverAbandoned struct{ river.HookDefaults }

func (*riverAbandoned) WorkEnd(ctx context.Context, _ *rivertype.JobRow, err error) error {
	deadline, _ := ctx.Deadline()
	series.JobEnded(deadline, time.Now())
	return err
}

func jobOutcome(err error) string {
	var cancel *river.JobCancelError
	var snooze *river.JobSnoozeError
	switch {
	case err == nil:
		return series.JobCompleted
	case errors.As(err, &cancel):
		return series.JobCancelled
	case errors.As(err, &snooze):
		return series.JobSnoozed
	default:
		return series.JobFailed
	}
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
