package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// RequestQuotaOverrides contains only configured rows. The caller selects
// applicable role IDs from the credential's request:create assignments.
type RequestQuotaOverrides struct {
	User   *request.Quota
	Roles  map[string]request.Quota
	Global *request.Quota
}

func LoadRequestQuotas(ctx context.Context, tx *store.Tx, userID string, kind slotdefinition.MediaKind, roleIDs []string) (RequestQuotaOverrides, error) {
	var empty RequestQuotaOverrides
	if err := slotdefinition.MediaKindValidator(kind); err != nil {
		return empty, err
	}
	var found int
	if err := tx.SQL.QueryRowContext(ctx, store.Bind(tx.IsPostgres(), "SELECT 1 FROM users WHERE id = ?"), userID).Scan(&found); err != nil {
		return empty, err
	}

	args := []any{kind, userID}
	scope := "default_subject = 'global' OR user_id = ?"
	if len(roleIDs) > 0 {
		for _, role := range roleIDs {
			if err := user.RoleValidator(user.Role(role)); err != nil {
				return empty, err
			}
			args = append(args, role)
		}
		scope += " OR default_subject IN (?" + strings.Repeat(",?", len(roleIDs)-1) + ")"
	}
	query := "SELECT user_id, default_subject, days, unit_limit FROM request_quota WHERE media_kind = ? AND (" + scope + ")"
	rows, err := tx.SQL.QueryContext(ctx, store.Bind(tx.IsPostgres(), query), args...)
	if err != nil {
		return empty, err
	}
	defer rows.Close()
	var result RequestQuotaOverrides
	for rows.Next() {
		var userID, defaultSubject sql.NullString
		var q request.Quota
		if err := rows.Scan(&userID, &defaultSubject, &q.Days, &q.Limit); err != nil {
			return empty, err
		}
		if err := q.Validate(); err != nil {
			return empty, err
		}
		switch {
		case userID.Valid:
			result.User = &q
		case defaultSubject.String == "global":
			result.Global = &q
		default:
			if result.Roles == nil {
				result.Roles = make(map[string]request.Quota)
			}
			result.Roles[defaultSubject.String] = q
		}
	}
	if err := rows.Err(); err != nil {
		return empty, err
	}
	return result, nil
}

// RequestSlotPolicy retains the inheritance marker (nil) for each list.
type RequestSlotPolicy struct {
	DefaultForRequests bool
	RequestableBy      []string
	AutoApproveFor     []string
}

func LoadRequestSlotPolicy(ctx context.Context, tx *store.Tx, id string, kind slotdefinition.MediaKind) (RequestSlotPolicy, error) {
	var p RequestSlotPolicy
	var allowed, auto []byte
	const query = "SELECT default_for_requests, requestable_by, auto_approve_for FROM slot_definitions WHERE id = ? AND media_kind = ?"
	if err := tx.SQL.QueryRowContext(ctx, store.Bind(tx.IsPostgres(), query), id, kind).Scan(&p.DefaultForRequests, &allowed, &auto); err != nil {
		return RequestSlotPolicy{}, err
	}
	var err error
	if p.RequestableBy, err = slotRoleIDs(allowed); err != nil {
		return RequestSlotPolicy{}, fmt.Errorf("requestable_by: %w", err)
	}
	if p.AutoApproveFor, err = slotRoleIDs(auto); err != nil {
		return RequestSlotPolicy{}, fmt.Errorf("auto_approve_for: %w", err)
	}
	return p, nil
}

func slotRoleIDs(raw []byte) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		return nil, err
	}
	if ids == nil {
		return nil, errors.New("expected role ID array")
	}
	for _, id := range ids {
		if err := user.RoleValidator(user.Role(id)); err != nil {
			return nil, err
		}
	}
	return ids, nil
}
