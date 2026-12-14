package health

import (
	"context"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent/healthissue"
)

func TestPruneResolved(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	old := now.Add(-8 * 24 * time.Hour)
	resolved := now.Add(-time.Hour)
	_, err = db.Catalog.HealthIssue.Create().
		SetCheckID("state_directory").SetSubjectKey("state").SetSeverity(healthissue.SeverityWarning).
		SetCode("platform.temp_space").SetFirstSeen(old).SetLastSeen(old).SetResolvedAt(resolved).
		Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := PruneResolved(ctx, db.Catalog, now)
	if err != nil || deleted != 1 {
		t.Fatalf("deleted = %d, err = %v", deleted, err)
	}
	remaining, err := db.Catalog.HealthIssue.Query().Count(ctx)
	if err != nil || remaining != 0 {
		t.Fatalf("remaining = %d", remaining)
	}
}