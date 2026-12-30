package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
)

func checkShutdownFence(t *testing.T, config DatabaseConfig) {
	ctx := context.WithoutCancel(t.Context())
	db := openConformanceStoreConfig(t, ctx, t.TempDir(), nil, config)
	if _, err := db.Queue.Insert(ctx, conformanceJob{Target: "shutdown"}, nil); err != nil {
		t.Fatal(err)
	}
	job := claimConformanceJob(t, ctx, db)
	fence, err := db.Claim(ctx, "movie:1", job.JobRow)
	if err != nil {
		t.Fatal(err)
	}

	err = db.Transact(ctx, func(tx *Tx) error {
		if err := db.CheckFence(ctx, tx, fence, job.JobRow); err != nil {
			return err
		}
		if err := tx.Publish(ctx, "movies", "shutdown-fence-test", nil); err != nil {
			return err
		}
		// The worker started its transaction in time but held it past
		// the cutoff, with a context it detached from the River attempt.
		db.queueCutoff.Store(new(time.Now().Add(-time.Second)))
		return nil
	})
	if !errors.Is(err, ErrStaleClaim) {
		t.Fatalf("completion across cutoff: %v", err)
	}
	assertConformanceFence(t, ctx, db, fence, job)
	assertConformanceRows(t, ctx, db.State.DB, conformanceRows{running: 1})
	if n := db.Catalog.Event.Query().Where(event.TypeEQ("shutdown-fence-test")).CountX(ctx); n != 0 {
		t.Fatalf("expired transaction committed %d events", n)
	}
}
