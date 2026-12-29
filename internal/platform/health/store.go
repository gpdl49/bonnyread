package health

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
)

const (
	EventTopic    = "health"
	EventFailed   = "health.failed"
	EventRestored = "health.restored"
)

// Event is the payload of a durable health transition event.
type Event struct {
	Type     string   `json:"type"`
	ID       string   `json:"id"`
	CheckID  string   `json:"checkId"`
	Code     string   `json:"code"`
	Severity Severity `json:"severity"`
	Subject  string   `json:"subject"`
}

type issueKey struct{ code, subject string }

// Apply merges the issues one check run reported into health_issue and
// publishes an event for each transition, all inside tx. Unchanged issues
// only advance last_seen; changed args are stored without an event. Active
// issues of this check and node that were not reported are resolved.
func Apply(ctx context.Context, tx *store.Tx, checkID, nodeID string, found []Issue, now time.Time) ([]Event, error) {
	reported := make(map[issueKey]Issue, len(found))
	order := make([]issueKey, 0, len(found))
	for _, issue := range found {
		key := issueKey{issue.Code, issue.Subject}
		prior, seen := reported[key]
		if !seen {
			order = append(order, key)
		}
		if !seen || issue.Severity.rank() > prior.Severity.rank() {
			reported[key] = issue
		}
	}
	rows, err := tx.Catalog.HealthIssue.Query().Where(
		healthissue.CheckID(checkID), healthissue.NodeID(nodeID), healthissue.ResolvedAtIsNil(),
	).Order(ent.Asc(healthissue.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	active := make(map[issueKey]*ent.HealthIssue, len(rows))
	for _, row := range rows {
		active[issueKey{row.Code, row.Subject}] = row
	}
	var events []Event
	for _, key := range order {
		issue := reported[key]
		args, err := json.Marshal(nonNilArgs(issue.Args))
		if err != nil {
			return nil, err
		}
		docs := issue.DocsURL
		if docs == "" {
			docs = DocsURL(issue.Code)
		}
		row := active[key]
		delete(active, key)
		if row == nil {
			created, err := tx.Catalog.HealthIssue.Create().
				SetCheckID(checkID).SetCode(issue.Code).SetSubject(issue.Subject).SetNodeID(nodeID).
				SetSeverity(healthissue.Severity(issue.Severity)).SetArgs(args).SetDocsURL(docs).
				SetFirstSeen(now).SetLastSeen(now).Save(ctx)
			if err != nil {
				return nil, err
			}
			events = append(events, transition(EventFailed, created))
			continue
		}
		changed := row.Severity != healthissue.Severity(issue.Severity)
		updated, err := tx.Catalog.HealthIssue.UpdateOne(row).
			SetSeverity(healthissue.Severity(issue.Severity)).SetArgs(args).SetDocsURL(docs).
			SetLastSeen(now).Save(ctx)
		if err != nil {
			return nil, err
		}
		if changed {
			events = append(events, transition(EventFailed, updated))
		}
	}
	for _, row := range rows {
		if active[issueKey{row.Code, row.Subject}] == nil {
			continue
		}
		resolved, err := tx.Catalog.HealthIssue.UpdateOne(row).SetResolvedAt(now).Save(ctx)
		if err != nil {
			return nil, err
		}
		events = append(events, transition(EventRestored, resolved))
	}
	for _, event := range events {
		if err := tx.Publish(ctx, EventTopic, event.Type, event); err != nil {
			return nil, err
		}
	}
	return events, nil
}

func transition(kind string, row *ent.HealthIssue) Event {
	return Event{
		Type: kind, ID: strconv.Itoa(row.ID), CheckID: row.CheckID, Code: row.Code,
		Severity: Severity(row.Severity), Subject: row.Subject,
	}
}

func nonNilArgs(args map[string]any) map[string]any {
	if args == nil {
		return map[string]any{}
	}
	return args
}

// ResolvedRetention is how long resolved issues are kept (PLT-108). The spec
// leaves the period open; seven days covers the PLT-089 five-minute resend
// window with a wide margin for review.
const ResolvedRetention = 7 * 24 * time.Hour

// PruneResolved deletes issues resolved before now minus ResolvedRetention.
func PruneResolved(ctx context.Context, catalog *ent.Client, now time.Time) (int, error) {
	return catalog.HealthIssue.Delete().
		Where(healthissue.ResolvedAtNotNil(), healthissue.ResolvedAtLT(now.Add(-ResolvedRetention))).
		Exec(ctx)
}
