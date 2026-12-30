package app

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
)

func TestStagedRequestHandlers(t *testing.T) { checkPlatformEngines(t, testStagedRequestHandlers) }

func testStagedRequestHandlers(t *testing.T, config store.DatabaseConfig) {
	ctx := t.Context()
	db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	app := &App{store: db, auditTransact: identity.NewAuditTransaction(db, httpapi.AuditMetadata)}
	app.setupRequests()
	c := db.Catalog
	for _, id := range []string{"alice", "bob"} {
		c.User.Create().SetID(id).SetKind("human").SetRole("member").SetUsername(id).SetUsernameFolded(id).SaveX(ctx)
	}
	c.SlotDefinition.Create().SetID("hd").SetName("HD").SetMediaKind("movie").SetQualityFamily("video").SetScoreDomain("movie").SetDiscriminator("hd").SaveX(ctx)
	for _, group := range []string{"A", "B"} {
		c.LibraryGroup.Create().SetID(group).SetName(group).SetNameFolded(group).SaveX(ctx)
		c.RootFolder.Create().SetID(group).SetPath("/synthetic/" + group).SetMarker(uuid.New()).SetMediaKind("movie").SetSlotDefinitionID("hd").SaveX(ctx)
		c.LibraryGroupMember.Create().SetRootFolderID(group).SetLibraryGroupID(group).SaveX(ctx)
	}
	create := func(owner, group string) string {
		t.Helper()
		item := c.Item.Create().SetKind("movie").SetCleanTitle("test").SetTitle("Test").SetSortKey(1).SaveX(ctx)
		if group != "" {
			title := c.Title.Create().SetKind("movie").SetMediaKind("movie").SetItemID(item.ID).SaveX(ctx)
			c.TitleSlot.Create().SetTitleID(title.ID).SetPath("test").SetRootFolderID(group).SetSlotDefinitionID("hd").SetQualityProfileID(1).SaveX(ctx)
		}
		var id int64
		err := db.Transact(ctx, func(tx *store.Tx) error {
			row, err := repo.CreateUserRequest(ctx, tx, repo.UserRequestInput{Requester: owner, Scope: request.Scope{Kind: "movie", SlotID: "hd", ItemID: item.ID}, Quota: request.Quota{Days: 7}, Now: time.Now()})
			if err == nil {
				id = row.ID
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(id, 10)
	}
	first := create("alice", "A")
	hidden := create("bob", "B")
	third := create("bob", "A")
	unplaced := create("alice", "")
	principal := func(role roleassignment.Role, group string) access.Principal {
		a := &ent.RoleAssignment{Role: role}
		if group != "" {
			a.LibraryGroups = []string{group}
		}
		p := draftRequestPrincipal(a)
		p.CredentialKind = access.CredentialSession
		p.CredentialID = "test"
		return p
	}
	manager := httpapi.WithPrincipal(ctx, principal("manager", "A"))
	owner := httpapi.WithPrincipal(ctx, principal("owner", ""))
	requester := httpapi.WithPrincipal(ctx, principal("requester", "A"))
	code := func(err error, want string) {
		t.Helper()
		if got := requestProblemCode(t, err); got != want {
			t.Fatalf("error = %q, want %q", got, want)
		}
	}

	limit := 1
	include := gen.ListUserRequestsParamsInclude("totalCount")
	page, err := app.ListUserRequests(manager, gen.ListUserRequestsParams{Limit: &limit, Include: &include})
	if err != nil || len(page.Items) != 1 || page.Items[0].Id != first || page.TotalCount == nil || *page.TotalCount != 2 {
		t.Fatalf("first page %+v %v", page, err)
	}
	cursor := page.NextCursor.MustGet()
	page, err = app.ListUserRequests(manager, gen.ListUserRequestsParams{Limit: &limit, Cursor: &cursor})
	if err != nil || len(page.Items) != 1 || page.Items[0].Id != third || !page.NextCursor.IsNull() || page.TotalCount != nil {
		t.Fatalf("next page %+v %v", page, err)
	}
	_, err = app.ListUserRequests(requester, gen.ListUserRequestsParams{Cursor: &cursor})
	code(err, "cursor_mismatch")
	page, err = app.ListUserRequests(requester, gen.ListUserRequestsParams{})
	if err != nil || len(page.Items) != 1 || page.Items[0].Id != first {
		t.Fatalf("own page %+v %v", page, err)
	}
	for _, id := range []string{hidden, unplaced, "999999"} {
		got, err := app.GetUserRequest(manager, id, gen.GetUserRequestParams{})
		code(err, "not_found")
		if got.ETag != "" || got.Body != nil {
			t.Fatal("hidden request disclosed")
		}
	}
	pending, err := app.GetUserRequest(manager, third, gen.GetUserRequestParams{})
	code(err, "")
	unchanged, err := app.GetUserRequest(manager, third, gen.GetUserRequestParams{IfNoneMatch: &pending.ETag})
	code(err, "")
	if !unchanged.NotModified || unchanged.Body != nil {
		t.Fatal("conditional read returned body")
	}
	params := gen.DeclineUserRequestParams{IdempotencyKey: "decision", IfMatch: `"stale"`}
	res, err := app.DeclineUserRequest(manager, third, params, nil)
	code(err, "precondition_failed")
	if res.ETag != pending.ETag || res.Body != nil {
		t.Fatal("incorrect precondition response")
	}
	for _, reason := range []string{"a\x00b", strings.Repeat("界", 513)} {
		_, err := app.DeclineUserRequest(manager, third, gen.DeclineUserRequestParams{IdempotencyKey: "reason", IfMatch: pending.ETag}, &gen.DeclineRequest{DeclineReason: &reason})
		code(err, "validation_failed")
	}
	params.IfMatch = pending.ETag
	reason := " " + strings.Repeat("界", 510) + " "
	declined := &gen.DeclineRequest{DeclineReason: &reason}
	res, err = app.DeclineUserRequest(manager, third, params, declined)
	code(err, "")
	if res.Body.DeclineReason == nil || *res.Body.DeclineReason != strings.TrimSpace(reason) {
		t.Fatalf("stored reason: %+v", res.Body.DeclineReason)
	}
	for _, row := range c.AuditEvent.Query().AllX(ctx) {
		if strings.Contains(fmt.Sprint(row), "界") {
			t.Fatal("audit holds the decline reason")
		}
	}
	for _, row := range c.Operation.Query().AllX(ctx) {
		if strings.Contains(string(row.Response), "界") {
			t.Fatal("receipt holds the decline reason")
		}
	}
	if res.Body.Status != gen.UserRequestStatusDeclined || res.Body.RequestedBy != "bob" || *res.Body.DecidedBy != "alice" || res.ETag == pending.ETag || res.Replayed {
		t.Fatalf("decision: %+v", res)
	}
	replayed, err := app.DeclineUserRequest(manager, third, params, declined)
	code(err, "")
	if !replayed.Replayed || replayed.ETag != res.ETag || replayed.Body.Status != gen.UserRequestStatusDeclined || *replayed.Body.DeclineReason != *res.Body.DeclineReason {
		t.Fatal("decision replay differs")
	}
	replayed, err = app.DeclineUserRequest(httpapi.WithPrincipal(ctx, principal("manager", "B")), third, params, declined)
	code(err, "not_found")
	if replayed.Body != nil || replayed.ETag != "" || replayed.Replayed {
		t.Fatal("replayed outside current scope")
	}
	_, err = app.DeclineUserRequest(manager, first, params, nil)
	code(err, "idempotency_key_reused")
	get, err := app.GetUserRequest(requester, first, gen.GetUserRequestParams{})
	code(err, "")
	withdraw := gen.WithdrawUserRequestParams{IdempotencyKey: "withdraw", IfMatch: get.ETag}
	_, err = app.WithdrawUserRequest(requester, third, withdraw)
	code(err, "not_found")
	res, err = app.WithdrawUserRequest(requester, first, withdraw)
	code(err, "")
	if res.Body.Status != gen.UserRequestStatusWithdrawn || *res.Body.WithdrawnBy != "alice" || res.Body.DecidedBy != nil {
		t.Fatalf("withdrawal %+v", res)
	}
	res, err = app.WithdrawUserRequest(requester, first, withdraw)
	code(err, "")
	if !res.Replayed {
		t.Fatal("withdraw replay missing")
	}
	if c.AuditEvent.Query().CountX(ctx) != 2 || c.Operation.Query().CountX(ctx) != 2 {
		t.Fatal("unexpected audit/receipt count")
	}

	// Fail after CAS in audit insertion; the old tag and key must still work.
	pre, err := app.GetUserRequest(owner, unplaced, gen.GetUserRequestParams{})
	code(err, "")
	withdraw = gen.WithdrawUserRequestParams{IdempotencyKey: "rollback", IfMatch: pre.ETag}
	broken := principal("owner", "")
	broken.CredentialKind = "invalid"
	if _, err := app.WithdrawUserRequest(httpapi.WithPrincipal(ctx, broken), unplaced, withdraw); err == nil {
		t.Fatal("expected audit rollback")
	}
	res, err = app.WithdrawUserRequest(owner, unplaced, withdraw)
	code(err, "")
	if res.Replayed || res.Body.Status != gen.UserRequestStatusWithdrawn {
		t.Fatal("rollback left receipt or mutation")
	}
	if c.AuditEvent.Query().CountX(ctx) != 3 || c.Operation.Query().CountX(ctx) != 3 {
		t.Fatal("rollback left extra rows")
	}
	// A season's request inherits the series TitleSlot placement. A requester
	// can see their own rows in A while a different assignment can see any in B.
	c.SlotDefinition.Create().SetID("tv-hd").SetName("TV HD").SetMediaKind("tv").SetQualityFamily("video").SetScoreDomain("tv").SetDiscriminator("hd").SaveX(ctx)
	c.RootFolder.Create().SetID("tv-root").SetPath("/synthetic/tv").SetMarker(uuid.New()).SetMediaKind("tv").SetSlotDefinitionID("tv-hd").SaveX(ctx)
	c.LibraryGroupMember.Create().SetRootFolderID("tv-root").SetLibraryGroupID("B").SaveX(ctx)
	series := c.Entity.Create().SetKind("series").SetTitle("TV").SetCleanTitle("tv").SetSortTitle("tv").SaveX(ctx)
	season := c.Entity.Create().SetKind("season").SetTitle("S1").SetCleanTitle("s1").SetSortTitle("s1").SetNumber(1).SetParentID(series.ID).SaveX(ctx)
	tv := c.Title.Create().SetKind("series").SetMediaKind("tv").SetSeriesType("standard").SetEntityID(series.ID).SaveX(ctx)
	c.TitleSlot.Create().SetTitleID(tv.ID).SetPath("tv").SetRootFolderID("tv-root").SetSlotDefinitionID("tv-hd").SetQualityProfileID(1).SaveX(ctx)
	var seasonRequest string
	if err := db.Transact(ctx, func(tx *store.Tx) error {
		row, err := repo.CreateUserRequest(ctx, tx, repo.UserRequestInput{Requester: "bob", Scope: request.Scope{Kind: "tv", SlotID: "tv-hd", EntityID: season.ID}, Quota: request.Quota{Days: 7}, Now: time.Now()})
		if err == nil {
			seasonRequest = strconv.FormatInt(row.ID, 10)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mixed := draftRequestPrincipal(&ent.RoleAssignment{Role: "requester", LibraryGroups: []string{"A"}}, &ent.RoleAssignment{Role: "manager", LibraryGroups: []string{"B"}})
	mixedCtx := httpapi.WithPrincipal(ctx, mixed)
	out, err := app.GetUserRequest(mixedCtx, seasonRequest, gen.GetUserRequestParams{})
	code(err, "")
	target, err := out.Body.Target.AsRequestEntityTarget()
	if err != nil || target.EntityId != strconv.FormatInt(season.ID, 10) {
		t.Fatalf("season target: %+v %v", target, err)
	}
	page, err = app.ListUserRequests(mixedCtx, gen.ListUserRequestsParams{})
	code(err, "")
	if len(page.Items) != 3 || page.Items[0].Id != first || page.Items[1].Id != hidden || page.Items[2].Id != seasonRequest {
		t.Fatalf("cross-assignment visibility: %+v", page.Items)
	}
	_, err = app.GetUserRequest(manager, seasonRequest, gen.GetUserRequestParams{})
	code(err, "not_found")

}
