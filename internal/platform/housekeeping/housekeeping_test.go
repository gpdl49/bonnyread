package housekeeping_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
)

func TestResolvedHealthHousekeeper(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	old, recent := now.Add(-health.ResolvedRetention-time.Minute), now.Add(-health.ResolvedRetention+time.Minute)
	for _, at := range []time.Time{old, recent} {
		if err := db.Catalog.HealthIssue.Create().
			SetCheckID("c").SetCode("x").SetSubject("s").SetSeverity(healthissue.SeverityInfo).
			SetFirstSeen(at).SetLastSeen(at).SetResolvedAt(at).
			Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	reg := housekeeping.NewRegistry()
	if err := reg.Register(housekeeping.Task{
		Name:    "platform.resolved_health",
		Timeout: time.Minute,
		Run: func(ctx context.Context) (housekeeping.Result, error) {
			n, err := health.PruneResolved(ctx, db.Catalog, now)
			return housekeeping.Result{Deleted: n}, err
		},
	}); err != nil {
		t.Fatal(err)
	}
	task, _ := reg.Lookup("platform.resolved_health")
	result, err := task.Run(ctx)
	if err != nil || result.Deleted != 1 {
		t.Fatalf("prune deleted %d (%v)", result.Deleted, err)
	}
}

func TestChildFailuresDoNotBlockSiblings(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	reg := housekeeping.NewRegistry()
	var succeeded atomic.Bool
	if err := reg.Register(housekeeping.Task{
		Name: "fail", Timeout: time.Second, Run: func(context.Context) (housekeeping.Result, error) {
			return housekeeping.Result{}, errors.New("boom")
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(housekeeping.Task{
		Name: "ok", Timeout: time.Second, Run: func(context.Context) (housekeeping.Result, error) {
			succeeded.Store(true)
			return housekeeping.Result{Deleted: 1}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	service := housekeeping.NewService(db, reg)
	workers := river.NewWorkers()
	service.RegisterWorkers(workers)
	if err := db.ConfigureQueue(workers); err != nil {
		t.Fatal(err)
	}
	if err := service.EnqueueParent(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Queue.StopAndCancel(context.Background()) }()
	deadline := time.After(15 * time.Second)
	for {
		if succeeded.Load() {
			failed, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds("housekeeping.task").States(rivertype.JobStateDiscarded))
			if err != nil {
				t.Fatal(err)
			}
			if len(failed.Jobs) >= 1 {
				break
			}
		}
		select {
		case <-deadline:
			t.Fatalf("tasks did not finish; ok=%v", succeeded.Load())
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !succeeded.Load() {
		t.Fatal("ok housekeeper never ran")
	}
}
