package health

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent/healthissue"
)

func TestIssueTransitions(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	check := "state_directory"
	node := "node-a"

	transition, err := applyOnce(ctx, db, check, &node, []Issue{{
		Code: "platform.temp_space", Severity: SeverityWarning, Subject: "state",
		Args: json.RawMessage(`{"freeBytes":1}`),
	}}, now)
	if err != nil || len(transition) != 1 || transition[0].kind != "health.failed" {
		t.Fatalf("first apply = %v, %v", transition, err)
	}

	transition, err = applyOnce(ctx, db, check, &node, []Issue{{
		Code: "platform.temp_space", Severity: SeverityError, Subject: "state",
		Args: json.RawMessage(`{"freeBytes":1}`),
	}}, now.Add(time.Minute))
	if err != nil || len(transition) != 1 || transition[0].kind != "health.failed" {
		t.Fatalf("severity apply = %v, %v", transition, err)
	}

	transition, err = applyOnce(ctx, db, check, &node, nil, now.Add(2*time.Minute))
	if err != nil || len(transition) != 1 || transition[0].kind != "health.restored" {
		t.Fatalf("restore apply = %v, %v", transition, err)
	}

	active, err := db.Catalog.HealthIssue.Query().Where(healthissue.ResolvedAtIsNil()).Count(ctx)
	if err != nil || active != 0 {
		t.Fatalf("active = %d, %v", active, err)
	}
}

func applyOnce(ctx context.Context, db *store.Store, check string, node *string, issues []Issue, now time.Time) ([]eventPayload, error) {
	var transition []eventPayload
	err := db.Transact(ctx, func(tx *store.Tx) error {
		var err error
		transition, err = Apply(ctx, tx, check, node, issues, now)
		return err
	})
	return transition, err
}