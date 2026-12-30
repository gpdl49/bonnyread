package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"slices"
	"strconv"
	"strings"

	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intentscope"
)

// Current placement of this catalog target in this version slot. A season
// or episode inherits its layout root's TitleSlot. UNION terminates even if
// old catalog data contains a cycle. An unplaced target has no library groups.
const requestRoots = `WITH RECURSIVE ancestors(id) AS (
	SELECT COALESCE(r.entity_id, (SELECT container_id FROM items WHERE id = r.item_id))
	UNION SELECT e.parent_id FROM entities e JOIN ancestors a ON e.id = a.id WHERE e.parent_id IS NOT NULL
)
SELECT ts.root_folder_id FROM title_slots ts JOIN titles t ON ts.title_id = t.id
WHERE ts.slot_definition_id = r.slot_definition_id AND t.media_kind = s.media_kind
AND (t.item_id = r.item_id OR t.entity_id IN (SELECT id FROM ancestors))
AND (r.item_id IS NULL OR s.media_kind <> 'tv' OR t.entity_id IN (
	SELECT season.parent_id FROM items i JOIN entities season ON season.id = i.container_id
	WHERE i.id = r.item_id AND i.kind = 'episode' AND season.kind = 'season'
))`

const requestFrom = " FROM intents r JOIN slot_definitions s ON s.id = r.slot_definition_id "
const requestGroups = "SELECT g.library_group_id FROM library_group_members g WHERE g.root_folder_id IN (" + requestRoots + ")"

func requestRecordQuery(client *ent.Client) *ent.IntentQuery {
	return client.Intent.Query().Where(repo.IsRequest).WithSlotDefinition().WithScope(func(q *ent.IntentScopeQuery) {
		q.Order(intentscope.ByEntityID())
	})
}

func requestResource(row *ent.Intent) (gen.UserRequest, error) {
	out := gen.UserRequest{Id: strconv.FormatInt(row.ID, 10), RequestedBy: requesterOf(row), SlotId: row.SlotDefinitionID,
		IncludeSpecials: row.IncludeSpecials, MediaKind: gen.UserRequestMediaKind(row.Edges.SlotDefinition.MediaKind), Status: gen.UserRequestStatus(row.Status),
		QuotaUnits: int64(row.QuotaUnits), CreatedAt: row.CreatedAt.UTC(), DecidedAt: row.DecidedAt, DecidedBy: row.DecidedBy, DeclineReason: row.DeclineReason,
		Preset: (*gen.RequestPreset)(row.Preset), SearchOnFulfil: &row.SearchOnFulfil, IgnoreQuota: &row.IgnoreQuota, FulfilledAt: row.FulfilledAt, WithdrawnAt: row.WithdrawnAt, WithdrawnBy: row.WithdrawnBy}
	if row.ItemID != nil {
		err := out.Target.FromRequestItemTarget(gen.RequestItemTarget{ItemId: strconv.FormatInt(*row.ItemID, 10)})
		return out, err
	}
	target := gen.RequestEntityTarget{EntityId: strconv.FormatInt(*row.EntityID, 10)}
	if len(row.Edges.Scope) > 0 {
		ids := make([]string, 0, len(row.Edges.Scope))
		for _, child := range row.Edges.Scope {
			ids = append(ids, strconv.FormatInt(child.EntityID, 10))
		}
		target.ChildEntityIds = &ids
	}
	err := out.Target.FromRequestEntityTarget(target)
	return out, err
}

func requestRow(ctx context.Context, tx *store.Tx, id string) (*ent.Intent, *access.Target, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != id {
		return nil, nil, problem(400, "validation_failed", "Invalid request ID.")
	}
	row, err := requestRecordQuery(tx.Catalog).Where(intent.IDEQ(n)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	target, err := requestTarget(ctx, tx.Catalog, tx.IsPostgres(), row)
	return row, target, err
}

func requestTarget(ctx context.Context, client *ent.Client, postgres bool, row *ent.Intent) (*access.Target, error) {
	target := &access.Target{Kind: string(row.Edges.SlotDefinition.MediaKind), OwnerID: requesterOf(row)}
	rows, err := client.QueryContext(ctx, store.Bind(postgres, "SELECT DISTINCT g.library_group_id"+requestFrom+"JOIN library_group_members g ON g.root_folder_id IN ("+requestRoots+") WHERE r.id=?"), row.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var group string
		if err := rows.Scan(&group); err != nil {
			return nil, err
		}
		target.LibraryGroups = append(target.LibraryGroups, group)
	}
	return target, rows.Err()
}

// RequestResult carries the version for 200, 304 and 412. Only successful
// resource responses have a body.
type RequestResult struct {
	Body        *gen.UserRequest
	ETag        string
	NotModified bool
	Replayed    bool
}

func requestTag(row *ent.Intent) string {
	return fmt.Sprintf(`"%d-%s-%d"`, row.ID, row.Status, row.UpdatedAt.UnixNano())
}

func requestTagMatches(header, tag string, weak bool) bool {
	for part := range strings.SplitSeq(header, ",") {
		part = strings.TrimSpace(part)
		if weak {
			if part == "*" {
				return true
			}
			part = strings.TrimPrefix(part, "W/")
		}
		if part == tag {
			return true
		}
	}
	return false
}

func (app *App) GetUserRequest(ctx context.Context, id string, params gen.GetUserRequestParams) (RequestResult, error) {
	var out RequestResult
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		row, target, err := requestRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := httpapi.AuthorizeRequestRead(requestPrincipal(ctx), target); err != nil {
			return err
		}
		view, err := app.requestView(ctx, tx, row)
		if err != nil {
			return err
		}
		out.ETag = view.tag()
		if params.IfNoneMatch != nil && requestTagMatches(*params.IfNoneMatch, out.ETag, true) {
			out.NotModified = true
			return nil
		}
		body, err := view.resource()
		if err == nil {
			out.Body = &body
		}
		return err
	})
	if err != nil {
		return RequestResult{}, requestapi.RecordDenied(ctx, app.AuditDenied, "getUserRequest", err)
	}
	return out, nil
}

// Project the existing authorizer onto SQL: for each media kind, ownership
// class and library group, Scope.Contains decides whether to include the row.
// A probe with an empty owner can only match an any-ownership assignment.
func requestListPredicate(p access.Principal, scope access.Scope) (string, []any) {
	var groups []string
	for _, a := range p.Assignments {
		groups = append(groups, a.LibraryGroups...)
	}
	slices.Sort(groups)
	groups = slices.Compact(groups)
	var terms []string
	var args []any
	for _, kind := range []string{access.KindTV, access.KindMovie, access.KindMusic, access.KindBook, access.KindComic} {
		for _, owner := range []string{"", p.UserID} {
			target := access.Target{Kind: kind, OwnerID: owner}
			all := scope.Contains(target)
			var allowed []string
			if !all {
				for _, group := range groups {
					target.LibraryGroups = []string{group}
					if scope.Contains(target) {
						allowed = append(allowed, group)
					}
				}
				if len(allowed) == 0 {
					continue
				}
			}
			term := "s.media_kind=?"
			args = append(args, kind)
			if owner != "" {
				term += " AND r.requested_by=?"
				args = append(args, owner)
			}
			if !all {
				term += " AND EXISTS (" + requestGroups + " AND g.library_group_id IN (?" + strings.Repeat(",?", len(allowed)-1) + "))"
				for _, group := range allowed {
					args = append(args, group)
				}
			}
			terms = append(terms, "("+term+")")
			if owner == "" && all {
				break
			}
		}
	}
	if len(terms) == 0 {
		return "1=0", nil
	}
	return "(" + strings.Join(terms, " OR ") + ")", args
}

func (app *App) ListUserRequests(ctx context.Context, params gen.ListUserRequestsParams) (gen.RequestPage, error) {
	p := requestPrincipal(ctx)
	scope, err := httpapi.RequestReadScope(p)
	if err != nil {
		return gen.RequestPage{}, requestapi.RecordDenied(ctx, app.AuditDenied, "listUserRequests", err)
	}
	limit := 50
	if params.Limit != nil {
		limit = *params.Limit
	}
	if limit < 1 || limit > 500 || (params.Include != nil && *params.Include != "totalCount") {
		return gen.RequestPage{}, problem(400, "validation_failed", "Invalid request list parameters.")
	}
	filter, args := requestListPredicate(p, scope)
	query := requestFrom + "WHERE r.origin = 'user_request' AND " + filter
	binding, err := json.Marshal([]any{"requests/id", p.UserID, filter, args})
	if err != nil {
		return gen.RequestPage{}, err
	}
	prefix := identity.TokenHash(string(binding)) + "/"
	var after int64
	if params.Cursor != nil {
		raw, err := base64.RawURLEncoding.DecodeString(*params.Cursor)
		position, ok := strings.CutPrefix(string(raw), prefix)
		id, parseErr := strconv.ParseInt(position, 10, 64)
		if err != nil || !ok || parseErr != nil || id <= 0 || strconv.FormatInt(id, 10) != position {
			return gen.RequestPage{}, problem(400, "cursor_mismatch", "Cursor does not match this request list.")
		}
		after = id
	}
	page := gen.RequestPage{Items: []gen.UserRequest{}, NextCursor: nullable.NewNullNullable[string]()}
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		if params.Include != nil {
			var count int
			if err := tx.SQL.QueryRowContext(ctx, store.Bind(tx.IsPostgres(), "SELECT COUNT(*)"+query), args...).Scan(&count); err != nil {
				return err
			}
			page.TotalCount = &count
		}
		pageQuery := "SELECT r.id" + query + " AND r.id>? ORDER BY r.id LIMIT ?"
		rows, err := tx.SQL.QueryContext(ctx, store.Bind(tx.IsPostgres(), pageQuery), append(args, after, limit+1)...)
		if err != nil {
			return err
		}
		var ids []int64
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		if len(ids) > limit {
			ids = ids[:limit]
			cursor := prefix + strconv.FormatInt(ids[limit-1], 10)
			page.NextCursor = nullable.NewNullableWithValue(base64.RawURLEncoding.EncodeToString([]byte(cursor)))
		}
		records, err := requestRecordQuery(tx.Catalog).Where(intent.IDIn(ids...)).Order(intent.ByID()).All(ctx)
		if err != nil {
			return err
		}
		views, err := app.requestViews(ctx, tx, records)
		if err != nil {
			return err
		}
		for _, view := range views {
			body, err := view.resource()
			if err != nil {
				return err
			}
			page.Items = append(page.Items, body)
		}
		return nil
	})
	if err != nil {
		return gen.RequestPage{}, err
	}
	return page, nil
}

// requesterOf returns a request's requester, or "" once the user is deleted
// (requested_by is SET NULL on user deletion).
func requesterOf(row *ent.Intent) string {
	if row.RequestedBy == nil {
		return ""
	}
	return *row.RequestedBy
}
