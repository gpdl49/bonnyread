package health

import (
	"context"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/store"
)

func TestEnqueueTriggeredDedupes(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	workers := river.NewWorkers()
	RegisterWorkers(workers, &Runner{Store: db, Checks: map[string]Check{}}, db.Catalog)
	if err := db.ConfigureQueue(workers, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.Queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Queue.StopAndCancel(ctx) }()

	if err := EnqueueTriggered(ctx, db.Queue, "download_client"); err != nil {
		t.Fatal(err)
	}
	if err := EnqueueTriggered(ctx, db.Queue, "download_client"); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds(RunKind).States(
		rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStatePending,
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows.Jobs) != 1 {
		t.Fatalf("jobs = %d", len(rows.Jobs))
	}
	if rows.Jobs[0].ScheduledAt == nil || rows.Jobs[0].ScheduledAt.Before(time.Now()) {
		t.Fatalf("scheduled at %#v", rows.Jobs[0].ScheduledAt)
	}
}