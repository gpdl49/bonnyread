package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"

	"context"
	"testing"
	"time"

	"github.com/riverqueue/river"
)

type conformanceJob struct {
	Target string `json:"target"`
}

// conformanceDeadline bounds a whole conformance test. It is a safety net,
// not a measured limit: a loaded -race runner (parallel packages, browser
// tests) has exceeded 10 s here while the assertions still held.
const conformanceDeadline = time.Minute

func (conformanceJob) Kind() string { return "sqlite_conformance" }

type conformanceWorker struct {
	river.WorkerDefaults[conformanceJob]
	run     func(context.Context, *river.Job[conformanceJob]) error
	timeout time.Duration
	retryAt time.Time
}

func (worker *conformanceWorker) Work(ctx context.Context, job *river.Job[conformanceJob]) error {
	return worker.run(ctx, job)
}

func (worker *conformanceWorker) Timeout(*river.Job[conformanceJob]) time.Duration {
	return worker.timeout
}

func (worker *conformanceWorker) NextRetry(*river.Job[conformanceJob]) time.Time {
	return worker.retryAt
}

func startConformanceQueue(t *testing.T, ctx context.Context, db *store.Store) {
	t.Helper()
	if err := db.Queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := db.Queue.StopAndCancel(stop); err != nil {
			t.Error(err)
		}
	})
}
