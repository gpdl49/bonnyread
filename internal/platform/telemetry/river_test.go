package telemetry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/gpdl49/bonnyread/internal/platform/logging"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series/seriestest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
)

type traceJob struct {
	Key string
}

func (traceJob) Kind() string { return "trace_test" }

type traceWorker struct {
	river.WorkerDefaults[traceJob]
	work   chan trace.SpanContext
	logger *slog.Logger
}

func (worker *traceWorker) Work(ctx context.Context, _ *river.Job[traceJob]) error {
	worker.logger.InfoContext(ctx, "job fixture ran")
	worker.work <- trace.SpanContextFromContext(ctx)
	return nil
}

func TestRiverTrace(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer provider.Shutdown(context.Background())
	defer telemetry.UseProvider(provider)()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var logs bytes.Buffer
	worker := &traceWorker{work: make(chan trace.SpanContext, 2), logger: logging.New(&logs, false, "test-node", nil)}
	workers := river.NewWorkers()
	river.AddWorker(workers, worker)
	if err := db.ConfigureQueue(workers); err != nil {
		t.Fatal(err)
	}
	const secret = "job-api-key"
	insert := func(ctx context.Context, linked bool) {
		t.Helper()
		err := db.Transact(ctx, func(tx *store.Tx) error {
			result, err := db.Queue.InsertTx(ctx, tx.SQL, traceJob{Key: secret}, &river.InsertOpts{
				Metadata: []byte(`{"caller":"job-api-key","large_number":9007199254740993}`),
			})
			if err != nil {
				return err
			}
			var metadata struct {
				Caller      string
				LargeNumber int64  `json:"large_number"`
				TraceParent string `json:"traceparent"`
			}
			if err := json.Unmarshal(result.Job.Metadata, &metadata); err != nil {
				return err
			}
			if metadata.Caller != secret || metadata.LargeNumber != 9007199254740993 || (metadata.TraceParent != "") != linked {
				t.Error("unexpected persisted River metadata")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	enqueueCtx, enqueuer := telemetry.Start(ctx, "enqueuer")
	insert(enqueueCtx, true)
	enqueuer.End()
	insert(ctx, false)

	if err := db.Queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer db.Queue.StopAndCancel(ctx)
	worked := make(map[trace.SpanID]bool)
	for range 2 {
		select {
		case span := <-worker.work:
			worked[span.SpanID()] = true
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err := db.Queue.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	records := bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte{'\n'})
	if len(records) != 2 {
		t.Fatalf("expected two JSON job records, got %d", len(records))
	}
	for _, line := range records {
		var entry struct {
			Node    string `json:"node"`
			JobID   int64  `json:"job_id"`
			Kind    string `json:"job_kind"`
			Attempt int    `json:"attempt"`
			TraceID string `json:"trace_id"`
			SpanID  string `json:"span_id"`
		}
		err := json.Unmarshal(line, &entry)
		spanID, spanErr := trace.SpanIDFromHex(entry.SpanID)
		traceID, traceErr := trace.TraceIDFromHex(entry.TraceID)
		if err != nil || spanErr != nil || traceErr != nil || !worked[spanID] || !traceID.IsValid() ||
			entry.Node != "test-node" || entry.JobID <= 0 || entry.Kind != "trace_test" || entry.Attempt != 1 {
			t.Fatal("job record missing JSON correlation fields")
		}
	}
	var jobs, linked int
	for _, span := range exporter.GetSpans() {
		if span.Name != "river trace_test" {
			continue
		}
		jobs++
		if span.Parent.IsValid() || span.SpanKind != trace.SpanKindConsumer ||
			!worked[span.SpanContext.SpanID()] || span.SpanContext.TraceID() == enqueuer.SpanContext().TraceID() {
			t.Fatalf("unexpected worker span: %+v", span)
		}
		if len(span.Links) != 0 {
			linked++
			parent := enqueuer.SpanContext()
			if len(span.Links) != 1 || span.Links[0].SpanContext.TraceID() != parent.TraceID() ||
				span.Links[0].SpanContext.SpanID() != parent.SpanID() {
				t.Fatalf("unexpected worker span links: %+v", span.Links)
			}
		}
		want := map[string]any{
			"messaging.system":           "river",
			"messaging.destination.name": river.QueueDefault,
			"bonnyread.job.attempt":      int64(1),
		}
		for _, attr := range span.Attributes {
			if attr.Value.AsInterface() != want[string(attr.Key)] {
				t.Errorf("unexpected attribute %v", attr)
			}
			delete(want, string(attr.Key))
		}
		if len(want) != 0 || strings.Contains(fmt.Sprint(span.Attributes, span.Events), secret) {
			t.Error("unexpected job attributes")
		}
	}
	if jobs != 2 || linked != 1 {
		t.Fatalf("exported %d job spans with %d links, want 2 and 1", jobs, linked)
	}
}

// TestRiverJobMetrics checks the job families of PLT-096.
func TestRiverJobMetrics(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	worker := &metricsWorker{done: make(chan struct{}, 2)}
	workers := river.NewWorkers()
	river.AddWorker(workers, worker)
	if err := db.ConfigureQueue(workers); err != nil {
		t.Fatal(err)
	}
	labels := func(outcome string) map[string]string {
		return map[string]string{"kind": "telemetry_metrics", "queue": river.QueueDefault, "outcome": outcome}
	}
	completed := seriestest.Value("bonnyread_jobs_executed_total", labels(series.JobCompleted))
	failed := seriestest.Value("bonnyread_jobs_executed_total", labels(series.JobFailed))
	if err := db.Queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer db.Queue.Stop(context.Background())
	for _, fail := range []bool{false, true} {
		if _, err := db.Queue.Insert(ctx, metricsJob{Fail: fail}, &river.InsertOpts{MaxAttempts: 1}); err != nil {
			t.Fatal(err)
		}
		<-worker.done
	}
	deadline := time.Now().Add(5 * time.Second)
	for seriestest.Value("bonnyread_jobs_executed_total", labels(series.JobFailed)) != failed+1 {
		if time.Now().After(deadline) {
			t.Fatal("the failed job was not counted")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if seriestest.Value("bonnyread_jobs_executed_total", labels(series.JobCompleted)) != completed+1 {
		t.Fatal("the completed job was not counted")
	}
	if seriestest.Value("bonnyread_worker_pool_size", map[string]string{"queue": river.QueueDefault}) != 1 {
		t.Fatal("the worker pool size was not recorded")
	}
}

// TestRiverAbandonedHook counts a job that returned 30 s after its timeout.
func TestRiverAbandonedHook(t *testing.T) {
	hook := telemetry.RiverHooks()[0].(rivertype.HookWorkEnd)
	before := seriestest.Value("bonnyread_job_abandoned_total", map[string]string{})
	late, cancel := context.WithDeadline(context.Background(), time.Now().Add(-31*time.Second))
	defer cancel()
	if err := hook.WorkEnd(late, &rivertype.JobRow{}, nil); err != nil {
		t.Fatal(err)
	}
	onTime, cancel2 := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel2()
	_ = hook.WorkEnd(onTime, &rivertype.JobRow{}, nil)
	_ = hook.WorkEnd(context.Background(), &rivertype.JobRow{}, nil)
	if got := seriestest.Value("bonnyread_job_abandoned_total", map[string]string{}); got != before+1 {
		t.Fatalf("abandoned = %v, want %v", got, before+1)
	}
}

type metricsJob struct {
	Fail bool `json:"fail"`
}

func (metricsJob) Kind() string { return "telemetry_metrics" }

type metricsWorker struct {
	river.WorkerDefaults[metricsJob]
	done chan struct{}
}

func (w *metricsWorker) Work(_ context.Context, job *river.Job[metricsJob]) error {
	defer func() { w.done <- struct{}{} }()
	if job.Args.Fail {
		return errors.New("synthetic failure")
	}
	return nil
}
