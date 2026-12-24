package app

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/oapi-codegen/nullable"
)

// PCD listings over HTTP (07-profiles PRF-044, PRF-107). Lists are
// cursor-paged by id ascending (API-024). A cursor names its list, its
// database and its kind set, so reusing it with any other returns 400
// cursor_mismatch (API-025). The profile resource is unscoped (IAM-062):
// the route authoriser's profile:read check admits the caller to every
// database, and an API key's cap applies there.
//
// Listings return identity, configuration, counts and, for conflicts, the
// three values PRF-044 requires. They never return upstream documents,
// patch authors (user identities are the user resource's, not profile's),
// name folds or the local_only flag. Reads are not audited (IAM-091).

const (
	pcdDatabasesCursor = "pcd-databases"
	pcdEntitiesCursor  = "pcd-entities"
	pcdConflictsCursor = "pcd-conflicts"
)

func (app *App) ListProfileDatabases(ctx context.Context, params gen.ListProfileDatabasesParams) (gen.ProfileDatabasePage, error) {
	body := gen.ProfileDatabasePage{Items: []gen.ProfileDatabase{}, NextCursor: nullable.NewNullNullable[string]()}
	scope := pcdDatabasesCursor
	after, err := pcdCursorPosition(params.Cursor, scope)
	if err != nil {
		return body, err
	}
	rows, next, err := app.store.ListPcdDatabases(ctx, after, pcdLimit(params.Limit))
	if err != nil {
		return body, err
	}
	for _, r := range rows {
		body.Items = append(body.Items, gen.ProfileDatabase{
			Id: r.ID, Name: r.Name, ShortName: r.ShortName, Kind: gen.ProfileDatabaseKind(r.Kind),
			Strategy: gen.ProfileDatabaseStrategy(r.Strategy), Writable: r.Writable,
			EntityCount: r.EntityCount, PendingConflicts: r.PendingConflicts,
			CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
		})
	}
	setPcdNextCursor(&body.NextCursor, scope, next)
	return body, nil
}

func (app *App) ListProfileDatabaseEntities(ctx context.Context, databaseID int64, params gen.ListProfileDatabaseEntitiesParams) (gen.ProfileEntitySummaryPage, error) {
	body := gen.ProfileEntitySummaryPage{Items: []gen.ProfileEntitySummary{}, NextCursor: nullable.NewNullNullable[string]()}
	filter, scope, err := pcdListFilter(pcdEntitiesCursor, databaseID, params.Kind, params.Cursor, params.Limit)
	if err != nil {
		return body, err
	}
	rows, next, err := app.store.ListPcdEntities(ctx, filter)
	if err != nil {
		return body, profileDatabaseProblem(err)
	}
	for _, r := range rows {
		body.Items = append(body.Items, gen.ProfileEntitySummary{
			Id: r.ID, DatabaseId: r.DatabaseID, Kind: gen.ProfileAggregate(r.Kind), Name: r.Name,
			Origin: gen.ProfileEntitySummaryOrigin(r.Origin), UpstreamPresent: r.UpstreamPresent, Revision: r.Revision,
			OverriddenPaths: r.OverriddenPaths, PendingConflicts: r.PendingConflicts, DraftPatches: r.DraftPatches,
		})
	}
	setPcdNextCursor(&body.NextCursor, scope, next)
	return body, nil
}

func (app *App) ListProfileDatabaseConflicts(ctx context.Context, databaseID int64, params gen.ListProfileDatabaseConflictsParams) (gen.ProfileConflictPage, error) {
	body := gen.ProfileConflictPage{Items: []gen.ProfileConflict{}, NextCursor: nullable.NewNullNullable[string]()}
	filter, scope, err := pcdListFilter(pcdConflictsCursor, databaseID, params.Kind, params.Cursor, params.Limit)
	if err != nil {
		return body, err
	}
	rows, next, err := app.store.ListPcdConflicts(ctx, filter)
	if err != nil {
		return body, profileDatabaseProblem(err)
	}
	for _, r := range rows {
		item := gen.ProfileConflict{
			PatchId: r.PatchID, EntityId: r.EntityID, EntityKind: gen.ProfileAggregate(r.EntityKind),
			EntityName: r.EntityName, EntityRevision: r.EntityRevision,
			Layer: gen.ProfilePatchLayer(r.Patch.Layer), Op: gen.ProfileConflictOp(r.Patch.Op), Path: r.Patch.Path,
			Base: jsonValue(r.Patch.Base), Value: jsonValue(r.Patch.Value), PendingUpstream: jsonValue(r.Patch.PendingUpstream),
		}
		if r.Reason != "" {
			reason := gen.ProfileConflictConflict(r.Reason)
			item.Conflict = &reason
		}
		body.Items = append(body.Items, item)
	}
	setPcdNextCursor(&body.NextCursor, scope, next)
	return body, nil
}

// pcdListFilter decodes the filters and cursor of a per-database list. The
// cursor scope is the list, the database and the sorted, deduplicated kind
// set, so the order or repetition of `kind` does not change it.
func pcdListFilter(list string, databaseID int64, kinds *gen.ProfileAggregateFilter, cursor *string, limit *int) (store.PcdListFilter, string, error) {
	filter := store.PcdListFilter{DatabaseID: databaseID, Limit: pcdLimit(limit)}
	var names []string
	if kinds != nil {
		for _, k := range *kinds {
			names = append(names, string(k))
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	for _, k := range names {
		filter.Kinds = append(filter.Kinds, merge.Aggregate(k))
	}
	scope := fmt.Sprintf("%s/%d/%s", list, databaseID, strings.Join(names, ","))
	after, err := pcdCursorPosition(cursor, scope)
	filter.After = after
	return filter, scope, err
}

func pcdLimit(limit *int) int {
	n := valueOf(limit)
	if n < 1 || n > 500 {
		return 50
	}
	return n
}

// pcdCursorPosition returns the id a cursor resumes after, 0 for none. The
// problem never echoes the cursor.
func pcdCursorPosition(cursor *string, scope string) (int64, error) {
	if cursor == nil {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(*cursor)
	cut := strings.LastIndexByte(string(raw), '/')
	if err != nil || cut < 0 || string(raw[:cut]) != scope {
		return 0, pcdCursorMismatch()
	}
	after, err := strconv.ParseInt(string(raw[cut+1:]), 10, 64)
	if err != nil || after <= 0 || strconv.FormatInt(after, 10) != string(raw[cut+1:]) {
		return 0, pcdCursorMismatch()
	}
	return after, nil
}

func setPcdNextCursor(target *nullable.Nullable[string], scope string, next int64) {
	if next > 0 {
		target.Set(base64.RawURLEncoding.EncodeToString([]byte(scope + "/" + strconv.FormatInt(next, 10))))
	}
}

func pcdCursorMismatch() error {
	return problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list")
}

func profileDatabaseProblem(err error) error {
	if ent.IsNotFound(err) {
		return problem(http.StatusNotFound, "not_found", "Profile database not found")
	}
	return err
}
