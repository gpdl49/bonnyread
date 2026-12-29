package health

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func apply(t *testing.T, db *store.Store, check, node string, issues []Issue, now time.Time) []Event {
	t.Helper()
	var events []Event
	if err := db.Transact(t.Context(), func(tx *store.Tx) error {
		var err error
		events, err = Apply(t.Context(), tx, check, node, issues, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return events
}

func kinds(events []Event) []string {
	out := make([]string, len(events))
	for i, e := range events {
		out[i] = e.Type + ":" + e.Code + ":" + string(e.Severity)
	}
	return out
}

func TestIssueTransitions(t *testing.T) {
	ctx := t.Context()
	db := openStore(t)
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	space := func(severity Severity, free int) Issue {
		return Issue{Code: CodeTempSpace, Severity: severity, Subject: "state", Args: map[string]any{"freeBytes": free}}
	}
	lock := Issue{Code: CodeWriterLockLost, Severity: SeverityError, Subject: "state"}

	steps := []struct {
		name   string
		issues []Issue
		want   []string
	}{
		{"new issues", []Issue{space(SeverityWarning, 10), lock}, []string{"health.failed:platform.temp_space:warning", "health.failed:platform.writer_lock_lost:error"}},
		{"unchanged", []Issue{space(SeverityWarning, 10), lock}, nil},
		{"args only", []Issue{space(SeverityWarning, 5), lock}, nil},
		{"severity change", []Issue{space(SeverityError, 5), lock}, []string{"health.failed:platform.temp_space:error"}},
		{"one resolves", []Issue{space(SeverityError, 5)}, []string{"health.restored:platform.writer_lock_lost:error"}},
		{"all resolve", nil, []string{"health.restored:platform.temp_space:error"}},
		{"raised again", []Issue{lock}, []string{"health.failed:platform.writer_lock_lost:error"}},
	}
	for i, step := range steps {
		got := kinds(apply(t, db, "state", "node-a", step.issues, start.Add(time.Duration(i)*time.Minute)))
		if !slices.Equal(got, step.want) {
			t.Fatalf("%s: events %v, want %v", step.name, got, step.want)
		}
	}

	rows, err := db.Catalog.HealthIssue.Query().Order(ent.Asc(healthissue.FieldID)).All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows %d, want 3 (two resolved, one re-raised)", len(rows))
	}
	tempSpace := rows[0]
	var args map[string]any
	if err := json.Unmarshal(tempSpace.Args, &args); err != nil || args["freeBytes"] != float64(5) {
		t.Fatalf("args not updated: %s (%v)", tempSpace.Args, err)
	}
	if !tempSpace.FirstSeen.Equal(start) || tempSpace.ResolvedAt == nil || !tempSpace.ResolvedAt.Equal(start.Add(5*time.Minute)) {
		t.Fatalf("temp space row %+v", tempSpace)
	}
	if rows[2].ResolvedAt != nil || rows[2].Code != CodeWriterLockLost || rows[2].NodeID != "node-a" || rows[2].DocsURL != DocsURL(CodeWriterLockLost) {
		t.Fatalf("re-raised row %+v", rows[2])
	}

	published, err := db.Catalog.Event.Query().Where(event.Topic(EventTopic)).Order(ent.Asc(event.FieldID)).All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(published) != 6 {
		t.Fatalf("durable events %d, want 6", len(published))
	}
	var first Event
	if err := json.Unmarshal(published[0].Data, &first); err != nil || first.Type != EventFailed ||
		first.CheckID != "state" || first.Code != CodeTempSpace || first.ID == "" || first.Subject != "state" {
		t.Fatalf("event payload %s (%v)", published[0].Data, err)
	}
}

func TestIssuesAreScopedByCheckAndNode(t *testing.T) {
	ctx := t.Context()
	db := openStore(t)
	now := time.Now().UTC()
	issue := Issue{Code: CodeJobBacklog, Severity: SeverityWarning, Subject: "queue"}
	apply(t, db, "jobs", "", []Issue{issue}, now)
	apply(t, db, "jobs", "", []Issue{issue, issue}, now)
	apply(t, db, "roots", "node-a", []Issue{{Code: CodeRootMissing, Severity: SeverityError, Subject: "library"}}, now)
	apply(t, db, "roots", "node-b", []Issue{{Code: CodeRootMissing, Severity: SeverityError, Subject: "library"}}, now)
	// A run of node-b resolves only node-b's issue.
	if got := kinds(apply(t, db, "roots", "node-b", nil, now)); len(got) != 1 {
		t.Fatalf("node-b resolution events %v", got)
	}
	active, err := db.Catalog.HealthIssue.Query().Where(healthissue.ResolvedAtIsNil()).Count(ctx)
	if err != nil || active != 2 {
		t.Fatalf("active issues %d (%v), want jobs and node-a", active, err)
	}
	// The partial unique index rejects a second active row for the same key.
	err = db.Catalog.HealthIssue.Create().SetCheckID("jobs").SetCode(CodeJobBacklog).SetSubject("queue").
		SetSeverity(healthissue.SeverityWarning).SetFirstSeen(now).SetLastSeen(now).Exec(ctx)
	if !ent.IsConstraintError(err) {
		t.Fatalf("duplicate active issue: %v", err)
	}
}

func TestPruneResolved(t *testing.T) {
	ctx := t.Context()
	db := openStore(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	create := func(subject string, resolved *time.Time) {
		t.Helper()
		if err := db.Catalog.HealthIssue.Create().SetCheckID("roots").SetCode(CodeRootMissing).SetSubject(subject).
			SetSeverity(healthissue.SeverityError).SetFirstSeen(now.Add(-30 * 24 * time.Hour)).
			SetLastSeen(now.Add(-30 * 24 * time.Hour)).SetNillableResolvedAt(resolved).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	old, recent := now.Add(-ResolvedRetention-time.Minute), now.Add(-ResolvedRetention+time.Minute)
	create("old", &old)
	create("recent", &recent)
	create("active", nil)
	deleted, err := PruneResolved(ctx, db.Catalog, now)
	if err != nil || deleted != 1 {
		t.Fatalf("deleted %d (%v)", deleted, err)
	}
	left, err := db.Catalog.HealthIssue.Query().Order(ent.Asc(healthissue.FieldSubject)).All(ctx)
	if err != nil || len(left) != 2 || left[0].Subject != "active" || left[1].Subject != "recent" {
		t.Fatalf("remaining %v (%v)", left, err)
	}
}
