package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func TestPruneJobRecordsDropsOrphanSubjects(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Catalog.Subject.Create().SetID("movie:1").SetGeneration(1).SetJobID(99).SetAttempt(1).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	deleted, err := store.PruneJobRecords(ctx, db.State.DB, now.Add(-time.Hour), now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Fatalf("deleted %d subject rows, want 1 orphan", deleted)
	}
}
