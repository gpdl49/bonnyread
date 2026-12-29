package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type auditCursor struct {
	At     time.Time `json:"at"`
	ID     string    `json:"id"`
	Filter string    `json:"f"`
}

// ListAuditEvents pages audit events newest first (IAM-092). The cursor is
// bound to the filters (API-025).
func ListAuditEvents(ctx context.Context, catalog *ent.Client, params gen.ListAuditEventsParams) (gen.AuditEvents, error) {
	limit := 50
	if params.Limit != nil {
		limit = *params.Limit
	}
	fingerprint, err := json.Marshal([]any{params.Actor, params.Action, params.Outcome, params.After, params.Before, params.Target})
	if err != nil {
		return gen.AuditEvents{}, err
	}
	sum := sha256.Sum256(fingerprint)
	filter := hex.EncodeToString(sum[:8])
	var position *identity.AuditPosition
	if params.Cursor != nil {
		var cursor auditCursor
		raw, err := base64.RawURLEncoding.DecodeString(*params.Cursor)
		if err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.ID == "" {
			return gen.AuditEvents{}, &Problem{Status: 400, Code: "cursor_mismatch", Detail: "Cursor is not valid for this list."}
		}
		if cursor.Filter != filter {
			return gen.AuditEvents{}, &Problem{Status: 400, Code: "cursor_mismatch", Detail: "Cursor does not match these filters."}
		}

		position = &identity.AuditPosition{At: cursor.At, ID: cursor.ID}
	}
	var outcome *string
	if params.Outcome != nil {
		outcome = new(string(*params.Outcome))
	}
	rows, more, err := identity.QueryAuditEvents(ctx, catalog, identity.AuditFilter{
		Actor: params.Actor, Action: params.Action, Target: params.Target, Outcome: outcome,
		After: params.After, Before: params.Before,
	}, position, limit)
	if err != nil {
		return gen.AuditEvents{}, err
	}
	page := gen.AuditEvents{Items: []gen.AuditEvent{}, NextCursor: nullable.NewNullNullable[string]()}
	if more {
		last := rows[limit-1]
		raw, err := json.Marshal(auditCursor{At: last.At, ID: last.ID, Filter: filter})
		if err != nil {
			return gen.AuditEvents{}, err
		}
		page.NextCursor = nullable.NewNullableWithValue(base64.RawURLEncoding.EncodeToString(raw))
	}
	actors, err := identity.AuditActorNames(ctx, catalog, rows)
	if err != nil {
		return gen.AuditEvents{}, err
	}
	for _, row := range rows {
		item, err := auditEventBody(row, actors[row.ActorUserID])
		if err != nil {
			return gen.AuditEvents{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}

func auditEventBody(row *ent.AuditEvent, username string) (gen.AuditEvent, error) {
	id, err := uuid.Parse(row.ID)
	if err != nil {
		return gen.AuditEvent{}, err
	}
	item := gen.AuditEvent{
		Id: openapi_types.UUID(id), At: row.At.UTC(), Action: row.Action, Outcome: gen.AuditOutcome(row.Outcome),
		RequestId: row.RequestID, OperationId: optionalString(row.OperationID), Ip: optionalString(row.IP),
		UserAgent: optionalString(row.UserAgent),
	}
	if row.ActorUserID != "" {
		if actor, err := uuid.Parse(row.ActorUserID); err == nil {
			value := openapi_types.UUID(actor)
			item.Actor.UserId = &value
		}
		item.Actor.Username = optionalString(username)
	}
	item.Actor.System = optionalString(row.ActorSystem)
	item.Actor.CredentialId = optionalString(row.ActorCredentialID)
	if row.ActorCredentialKind != "" {
		kind := gen.AuditEventActorCredentialKind(row.ActorCredentialKind)
		item.Actor.CredentialKind = &kind
	}
	if row.TargetType != "" {
		item.Target = &struct {
			Id   *string `json:"id,omitempty"`
			Name *string `json:"name,omitempty"`
			Type string  `json:"type"`
		}{Id: optionalString(row.TargetID), Name: optionalString(row.TargetName), Type: row.TargetType}
	}
	if row.Diff != nil {
		diff := row.Diff
		item.Diff = &diff
	}
	return item, nil
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
