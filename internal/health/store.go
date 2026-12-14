package health

import (
	"context"
	"encoding/json"
	"time"

	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/healthissue"
)

type activeKey struct {
	check   string
	subject string
	node    string
}

// Apply merges reported issues into health_issue rows and returns SSE payloads for transitions.
func Apply(ctx context.Context, tx *store.Tx, checkID string, nodeID *string, found []Issue, now time.Time) ([]eventPayload, error) {
	active := make(map[activeKey]Issue, len(found))
	for _, issue := range found {
		key := activeKey{check: checkID, subject: issue.Subject, node: nodeString(nodeID)}
		if prior, ok := active[key]; ok && severityRank(prior.Severity) >= severityRank(issue.Severity) {
			continue
		}
		active[key] = issue
	}
	query := tx.Catalog.HealthIssue.Query().Where(
		healthissue.CheckIDEQ(checkID),
		healthissue.ResolvedAtIsNil(),
	)
	if nodeID == nil {
		query = query.Where(healthissue.NodeIDIsNil())
	} else {
		query = query.Where(healthissue.NodeIDEQ(*nodeID))
	}
	rows, err := query.All(ctx)
	if err != nil {
		return nil, err
	}
	existing := make(map[activeKey]*ent.HealthIssue, len(rows))
	for _, row := range rows {
		key := activeKey{check: row.CheckID, subject: row.SubjectKey, node: nodeString(row.NodeID)}
		existing[key] = row
	}
	var events []eventPayload
	for key, issue := range active {
		args := issue.Args
		if args == nil {
			args = json.RawMessage(`{}`)
		}
		row := existing[key]
		if row == nil {
			created, err := tx.Catalog.HealthIssue.Create().
				SetCheckID(checkID).
				SetSubjectKey(issue.Subject).
				SetNillableNodeID(nodeID).
				SetSeverity(healthissue.Severity(issue.Severity)).
				SetCode(issue.Code).
				SetArgs(args).
				SetDocsURL(issue.DocsURL).
				SetFirstSeen(now).
				SetLastSeen(now).
				Save(ctx)
			if err != nil {
				return nil, err
			}
			events = append(events, failedEvent(created))
			continue
		}
		delete(existing, key)
		if row.Severity == healthissue.Severity(issue.Severity) && row.Code == issue.Code && string(row.Args) == string(args) {
			if err := tx.Catalog.HealthIssue.UpdateOneID(row.ID).SetLastSeen(now).Exec(ctx); err != nil {
				return nil, err
			}
			continue
		}
		if err := tx.Catalog.HealthIssue.UpdateOneID(row.ID).
			SetSeverity(healthissue.Severity(issue.Severity)).
			SetCode(issue.Code).
			SetArgs(args).
			SetDocsURL(issue.DocsURL).
			SetLastSeen(now).
			Exec(ctx); err != nil {
			return nil, err
		}
		updated, err := tx.Catalog.HealthIssue.Get(ctx, row.ID)
		if err != nil {
			return nil, err
		}
		events = append(events, failedEvent(updated))
	}
	for key, row := range existing {
		if err := tx.Catalog.HealthIssue.UpdateOneID(row.ID).SetResolvedAt(now).SetLastSeen(now).Exec(ctx); err != nil {
			return nil, err
		}
		events = append(events, restoredEvent(row, now))
		_ = key
	}
	return events, nil
}

func severityRank(severity Severity) int {
	switch severity {
	case SeverityError:
		return 3
	case SeverityWarning:
		return 2
	default:
		return 1
	}
}

func nodeString(id *string) string {
	if id == nil {
		return ""
	}
	return *id
}

type eventPayload struct {
	topic string
	kind  string
	body  map[string]any
}

func failedEvent(row *ent.HealthIssue) eventPayload {
	return eventPayload{
		topic: "health",
		kind:  "health.failed",
		body: map[string]any{
			"type": "health.failed", "checkId": row.CheckID, "subject": row.SubjectKey,
			"severity": row.Severity, "code": row.Code, "id": row.ID,
		},
	}
}

func restoredEvent(row *ent.HealthIssue, at time.Time) eventPayload {
	return eventPayload{
		topic: "health",
		kind:  "health.restored",
		body: map[string]any{
			"type": "health.restored", "checkId": row.CheckID, "subject": row.SubjectKey,
			"id": row.ID, "resolvedAt": at.UTC().Format(time.RFC3339),
		},
	}
}

func publishTransitions(ctx context.Context, tx *store.Tx, payloads []eventPayload) error {
	for _, payload := range payloads {
		if err := tx.Publish(ctx, payload.topic, payload.kind, payload.body); err != nil {
			return err
		}
	}
	return nil
}