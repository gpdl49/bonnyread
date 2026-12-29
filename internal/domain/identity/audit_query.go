package identity

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// AuditFilter selects persisted events.
type AuditFilter struct {
	Actor                   *uuid.UUID
	Action, Target, Outcome *string
	After, Before           *time.Time
}

// AuditPosition identifies the last event on the preceding page.
type AuditPosition struct {
	At time.Time
	ID string
}

// QueryAuditEvents returns a page plus whether another page exists.
func QueryAuditEvents(ctx context.Context, client *ent.Client, params AuditFilter, position *AuditPosition, limit int) ([]*ent.AuditEvent, bool, error) {
	var filters []predicate.AuditEvent
	if params.Actor != nil {
		filters = append(filters, auditevent.ActorUserIDEQ(params.Actor.String()))
	}
	if params.Action != nil {
		filters = append(filters, auditevent.ActionEQ(*params.Action))
	}
	if params.Target != nil {
		filters = append(filters, auditevent.TargetIDEQ(*params.Target))
	}
	if params.Outcome != nil {
		filters = append(filters, auditevent.OutcomeEQ(auditevent.Outcome(*params.Outcome)))
	}
	if params.After != nil {
		filters = append(filters, auditevent.AtGT(params.After.UTC()))
	}
	if params.Before != nil {
		filters = append(filters, auditevent.AtLT(params.Before.UTC()))
	}
	query := client.AuditEvent.Query().Where(filters...)
	if position != nil {
		query.Where(auditevent.Or(auditevent.AtLT(position.At), auditevent.And(auditevent.AtEQ(position.At), auditevent.IDLT(position.ID))))
	}
	rows, err := query.Order(ent.Desc(auditevent.FieldAt), ent.Desc(auditevent.FieldID)).Limit(limit + 1).All(ctx)
	if err != nil {
		return nil, false, err
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	return rows, more, nil
}

// AuditActorNames resolves the current display names attached to a page.
func AuditActorNames(ctx context.Context, client *ent.Client, rows []*ent.AuditEvent) (map[string]string, error) {
	actors := map[string]string{}
	for _, row := range rows {
		if row.ActorUserID != "" {
			actors[row.ActorUserID] = ""
		}
	}
	if len(actors) > 0 {
		ids := make([]string, 0, len(actors))
		for id := range actors {
			ids = append(ids, id)
		}
		users, err := client.User.Query().Where(user.IDIn(ids...)).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, u := range users {
			actors[u.ID] = u.Username
		}
	}
	return actors, nil
}
