package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"strconv"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

func TestStagedRequestApproval(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := newTVImportFixture(t, config)
		app, c := f.app, f.app.store.Catalog
		for _, id := range []string{"alice", "bob"} {
			c.User.Create().SetID(id).SetKind("human").SetUsername(id).SetUsernameFolded(id).SetRole("member").SaveX(ctx)
		}
		// Existing episode requests predate the season-unit quota check at creation.
		newRequest := func(actor string) *ent.Intent {
			row := c.Intent.Create().SetOrigin(intent.OriginUserRequest).SetRequestedBy(actor).SetItemID(f.info.ID).SetTargetKey(model.ItemTargetKey(f.info.ID)).
				SetSlotDefinitionID(tv.MonitoringSlotID).SetIncludeSpecials(false).SetQuotaUnits(1).SetStatus("pending").SaveX(ctx)
			return c.Intent.GetX(ctx, row.ID)
		}
		a, b := newRequest("alice"), newRequest("bob")
		moderator := draftRequestPrincipal(&ent.RoleAssignment{Role: "manager"})
		moderator.CredentialKind = access.CredentialSession
		acting := httpapi.WithPrincipal(ctx, moderator)
		id := func(row *ent.Intent) string { return strconv.FormatInt(row.ID, 10) }
		ap := gen.ApproveUserRequestParams{IfMatch: requestapi.RequestTag(a, nil), IdempotencyKey: "approve-a"}
		bp := gen.ApproveUserRequestParams{IfMatch: requestapi.RequestTag(b, nil), IdempotencyKey: "approve-b"}
		c.ItemSlot.UpdateOneID(f.slot.ID).SetMonitored(false).SetCoverage("partial").SaveX(ctx)
		countChanges := func() int { return c.Event.Query().Where(event.TypeEQ("item_slot.monitoring_changed")).CountX(ctx) }
		before := countChanges()
		noEffects := func() {
			t.Helper()
			row := c.Intent.GetX(ctx, a.ID)
			if row.Status != "pending" || row.DecidedBy != nil || row.FulfilledAt != nil || c.ItemSlot.GetX(ctx, f.slot.ID).Monitored || countChanges() != before {
				t.Fatalf("failed approval left effects: %+v", row)
			}
			if c.AuditEvent.Query().Where(auditevent.OperationIDEQ("approveUserRequest")).CountX(ctx) != 0 {
				t.Fatal("failed approval left audit")
			}
		}
		hidden := moderator
		hidden.Assignments = []access.Assignment{{Role: "manager", Grants: []string{"request:*"}, LibraryGroups: []string{"other"}}}
		if _, err := app.ApproveUserRequest(httpapi.WithPrincipal(ctx, hidden), id(a), ap, nil); requestProblemCode(t, err) != "not_found" {
			t.Fatalf("hidden approval: %v", err)
		}
		stale := ap
		stale.IfMatch = `"stale"`
		if got, err := app.ApproveUserRequest(acting, id(a), stale, nil); requestProblemCode(t, err) != "precondition_failed" || got.ETag != ap.IfMatch {
			t.Fatalf("stale approval: %+v %v", got, err)
		}
		c.Item.UpdateOneID(f.info.ID).SetCatalogState("stub").SaveX(ctx)
		if _, err := app.ApproveUserRequest(acting, id(a), ap, nil); requestProblemCode(t, err) != "conflict" {
			t.Fatalf("approved stub: %v", err)
		}
		c.Item.UpdateOneID(f.info.ID).SetCatalogState("complete").SaveX(ctx)
		noEffects()
		// Fail audit after monitoring, the CAS and the fulfilment stamp.
		broken := moderator
		broken.CredentialKind = "invalid"
		if _, err := app.ApproveUserRequest(httpapi.WithPrincipal(ctx, broken), id(a), ap, nil); err == nil {
			t.Fatal("expected failed audit")
		}
		noEffects()

		first, err := app.ApproveUserRequest(acting, id(a), ap, nil)
		if err != nil || first.Body == nil || first.Body.Status != gen.UserRequestStatusApproved || first.Replayed {
			t.Fatalf("approval: %+v %v", first, err)
		}
		s := c.ItemSlot.GetX(ctx, f.slot.ID)
		if !s.Monitored || s.Coverage != "partial" || s.Version != f.slot.Version+1 || countChanges() != before+1 {
			t.Fatalf("monitoring: %+v", s)
		}
		second, err := app.ApproveUserRequest(acting, id(b), bp, nil)
		if err != nil || second.Body.RequestedBy != "bob" || second.Replayed {
			t.Fatalf("overlap: %+v %v", second, err)
		}
		for _, r := range []*ent.Intent{a, b} {
			saved := c.Intent.GetX(ctx, r.ID)
			if saved.FulfilledAt == nil || saved.Status != "approved" || *saved.RequestedBy != *r.RequestedBy {
				t.Fatalf("missing fulfilment: %+v", saved)
			}
		}
		if _, err := app.WithdrawUserRequest(acting, id(a), gen.WithdrawUserRequestParams{IdempotencyKey: "withdraw-a", IfMatch: first.ETag}); err != nil {
			t.Fatal(err)
		}
		replay, err := app.ApproveUserRequest(acting, id(a), ap, nil)
		if err != nil || !replay.Replayed || replay.ETag != first.ETag || replay.Body.Status != gen.UserRequestStatusApproved || c.Intent.GetX(ctx, a.ID).Status != "withdrawn" {
			t.Fatalf("replay: %+v %v", replay, err)
		}
		if got, err := app.ApproveUserRequest(httpapi.WithPrincipal(ctx, hidden), id(a), ap, nil); requestProblemCode(t, err) != "not_found" || got.Body != nil {
			t.Fatalf("out-of-scope replay: %+v %v", got, err)
		}
		if c.ItemSlot.GetX(ctx, s.ID).Version != s.Version || countChanges() != before+1 || c.TVSearch.Query().CountX(ctx) != 0 || c.Download.Query().CountX(ctx) != 0 || c.AuditEvent.Query().Where(auditevent.OperationIDEQ("approveUserRequest")).CountX(ctx) != 2 {
			t.Fatal("overlap or replay repeated effects")
		}
	})
}
