package app

import (
	"errors"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"testing"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

// Creation enforces the stored quotas and slot role lists, and the quota reads
// report the same figures.
func TestCreationUsesStoredRequestPolicy(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		h := newFulfilHarness(t, config)
		c := h.catalog()
		c.LibraryGroup.Create().SetID("tv").SetName("TV").SetNameFolded("tv").ExecX(ctx)
		c.LibraryGroupMember.Create().SetRootFolderID(tv.MonitoringRootID).SetLibraryGroupID("tv").ExecX(ctx)
		c.RoleAssignment.Create().SetUserID("alice").SetRole("requester").SetSource("manual").SetLibraryGroups([]string{"tv"}).ExecX(ctx)
		// scoped is alice as signed in: limited to one library group.
		rows, err := identity.LoadAssignments(ctx, c, "alice")
		h.must(err)
		assignments, grants := access.ScopedAssignments(c.User.GetX(ctx, "alice"), rows)
		scoped := h.alice
		scoped.Assignments, scoped.Grants = assignments, grants

		slot := func(change func(*ent.SlotDefinitionUpdateOne)) {
			c.SlotDefinition.UpdateOneID(tv.MonitoringSlotID).ClearRequestableBy().ClearAutoApproveFor().ExecX(ctx)
			update := c.SlotDefinition.UpdateOneID(tv.MonitoringSlotID)
			change(update)
			update.ExecX(ctx)
		}
		quota := func(limit, used int64, days int) {
			t.Helper()
			got, err := h.core.GetMyRequestQuota(httpapi.WithPrincipal(ctx, scoped))
			h.must(err)
			if tv := got["tv"]; tv.Days != days || tv.Limit.MustGet() != limit || tv.Used != used || tv.Remaining.MustGet() != max(0, limit-used) {
				t.Fatalf("quota = %+v, want %d of %d used", tv, used, limit)
			}
		}
		exceeded := func(p access.Principal, target, limit, used int64) {
			t.Helper()
			before := c.Intent.Query().Where(intent.OriginEQ(intent.OriginUserRequest)).CountX(ctx)
			_, err := h.create(p, target)
			var refused httpapi.ExtendedProblem
			if !errors.As(err, &refused) {
				t.Fatalf("expected quota problem: %v", err)
			}
			if quota, ok := refused.ProblemBody("req").(gen.QuotaExceededProblem); !ok || quota.Code != "quota_exceeded" || int64(quota.Limit) != limit || int64(quota.Used) != used {
				t.Fatalf("creation over a quota of %d with %d used: %v", limit, used, err)
			}
			if c.Intent.Query().Where(intent.OriginEQ(intent.OriginUserRequest)).CountX(ctx) != before {
				t.Fatal("a refused request was stored")
			}
		}
		created := func(p access.Principal, target int64, status gen.UserRequestStatus) {
			t.Helper()
			res, err := h.create(p, target)
			if err != nil || res.Body.Status != status || (res.Body.FulfilledAt != nil) != (status == gen.UserRequestStatusApproved) {
				t.Fatalf("created %+v, %v; want %s", res.Body, err, status)
			}
		}

		// The slot's lists replace the defaults, also when they are empty.
		placed, unplaced := h.ingest(), h.ingest()
		slot(func(u *ent.SlotDefinitionUpdateOne) { u.SetRequestableBy([]string{}) })
		for _, p := range []access.Principal{h.alice, h.mod} {
			if _, err := h.create(p, placed[1]); requestProblemCode(t, err) != "slot_not_requestable" {
				t.Fatalf("closed slot: %v", err)
			}
		}
		if n := c.AuditEvent.Query().Where(auditevent.OutcomeEQ("denied")).CountX(ctx); n != 2 {
			t.Fatalf("%d denials were audited", n)
		}
		slot(func(u *ent.SlotDefinitionUpdateOne) { u.SetAutoApproveFor([]string{"requester"}) })
		created(h.alice, placed[1], gen.UserRequestStatusApproved)
		created(h.mod, h.ingest()[1], gen.UserRequestStatusPending)
		slot(func(*ent.SlotDefinitionUpdateOne) {})
		created(h.mod, h.ingest()[1], gen.UserRequestStatusApproved)
		created(h.alice, unplaced[1], gen.UserRequestStatusPending)

		// A user override comes before the role's. Usage is the whole library's,
		// even for a requester who sees one library group.
		got, err := h.core.GetMyRequestQuota(httpapi.WithPrincipal(ctx, scoped))
		h.must(err)
		if tv := got["tv"]; !tv.Limit.IsNull() || !tv.Remaining.IsNull() || tv.Used != 2 {
			t.Fatalf("unconfigured quota = %+v", tv)
		}
		user := c.RequestQuota.Create().SetMediaKind("tv").SetUserID("alice").SetDays(11).SetUnitLimit(2).SaveX(ctx)
		role := c.RequestQuota.Create().SetMediaKind("tv").SetDefaultSubject("requester").SetDays(17).SetUnitLimit(3).SaveX(ctx)
		c.RequestQuota.Create().SetMediaKind("tv").SetDefaultSubject("global").SetDays(23).SetUnitLimit(0).ExecX(ctx)
		c.RequestQuota.Create().SetMediaKind("movie").SetUserID("alice").SetDays(7).SetUnitLimit(0).ExecX(ctx)
		// Reopen a catalog populated using the existing schema and verify all
		// three stored policies keep their values and are enforced in turn.
		h.reopen()
		c = h.catalog()
		quota(2, 2, 11)
		exceeded(scoped, placed[2], 2, 2)
		exceeded(h.alice, unplaced[2], 2, 2)
		c.RequestQuota.DeleteOne(user).ExecX(ctx)
		quota(3, 2, 17)
		created(scoped, placed[2], gen.UserRequestStatusPending)
		quota(3, 3, 17)
		exceeded(h.alice, unplaced[2], 3, 3)
		// Removing the last role setting exposes the stored global limit.
		c.RequestQuota.DeleteOne(role).ExecX(ctx)
		quota(0, 3, 23)
		exceeded(h.alice, unplaced[2], 0, 3)
		// A user override without a limit is unlimited.
		c.RequestQuota.Create().SetMediaKind("tv").SetUserID("alice").SetDays(7).ExecX(ctx)
		created(h.alice, unplaced[2], gen.UserRequestStatusPending)
	})
}
