package app

import (
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
)

// Use the same built-in grants and scope conversion as authenticated users.
func draftRequestPrincipal(rows ...*ent.RoleAssignment) access.Principal {
	u := &ent.User{ID: "alice"}
	assignments, grants := access.ScopedAssignments(u, rows)
	return access.Principal{UserID: u.ID, Assignments: assignments, Grants: grants}
}

func requestProblemCode(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		return ""
	}
	var problem *httpapi.Problem
	if !errors.As(err, &problem) {
		t.Fatalf("unexpected error %v", err)
	}
	return problem.Code
}

func TestDraftRequestRoleMatrix(t *testing.T) {
	own := &access.Target{Kind: "tv", LibraryGroups: []string{"A"}, OwnerID: "alice"}
	other := &access.Target{Kind: "tv", LibraryGroups: []string{"A"}, OwnerID: "bob"}
	for _, tc := range []struct {
		role                                                  roleassignment.Role
		create, otherRead, ownWithdraw, otherWithdraw, decide string
		auto                                                  bool
	}{
		{"owner", "", "", "", "", "", true},
		{"admin", "", "", "", "", "", true},
		{"manager", "", "", "", "", "", true},
		{"member", "", "", "", "forbidden", "forbidden", true},
		{"requester", "", "not_found", "", "not_found", "forbidden", false},
		{"viewer", "forbidden", "not_found", "forbidden", "forbidden", "forbidden", false},
		{"service", "forbidden", "forbidden", "forbidden", "forbidden", "forbidden", false},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			p := draftRequestPrincipal(&ent.RoleAssignment{Role: tc.role, Kinds: []string{"tv"}, LibraryGroups: []string{"A"}})
			for _, target := range []*access.Target{own, other} {
				want := tc.otherRead
				if target == own && tc.role != "service" {
					want = ""
				}
				if got := requestProblemCode(t, httpapi.AuthorizeRequestRead(p, target)); got != want {
					t.Errorf("read %s: %q want %q", target.OwnerID, got, want)
				}
				scope, err := httpapi.RequestReadScope(p)
				if got := err == nil && scope.Contains(*target); got != (want == "") {
					t.Errorf("list visibility for %s: %v", target.OwnerID, got)
				}
			}
			for _, w := range []struct {
				op     string
				target *access.Target
				code   string
				auto   bool
			}{
				{"createUserRequest", own, tc.create, tc.auto},
				{"withdrawUserRequest", own, tc.ownWithdraw, false},
				{"withdrawUserRequest", other, tc.otherWithdraw, false},
				{"approveUserRequest", other, tc.decide, false},
				{"declineUserRequest", other, tc.decide, false},
			} {
				entered := false
				err := httpapi.WithAuthorizedRequestWrite(p, httpapi.RequestWrite{Operation: w.op, Target: w.target, SlotRights: httpapi.DefaultRequestSlotRights(true)}, func(auto bool) error {
					entered = true
					if auto != w.auto {
						t.Errorf("%s auto = %v", w.op, auto)
					}
					return nil
				})
				if got := requestProblemCode(t, err); got != w.code || entered != (w.code == "") {
					t.Errorf("%s(%s): %q callback=%v", w.op, w.target.OwnerID, got, entered)
				}
			}
		})
	}
}

func TestDraftRequestSlotScopeBeforeReplay(t *testing.T) {
	a := access.Target{Kind: "tv", LibraryGroups: []string{"A"}, OwnerID: "alice"}
	b := access.Target{Kind: "tv", LibraryGroups: []string{"B"}, OwnerID: "bob"}
	outOfScope := access.Target{Kind: "movie", LibraryGroups: []string{"A"}, OwnerID: "alice"}
	p := draftRequestPrincipal(&ent.RoleAssignment{Role: "requester", Kinds: []string{"tv"}, LibraryGroups: []string{"A"}}, &ent.RoleAssignment{Role: "manager", LibraryGroups: []string{"B"}})
	p.Role = "manager" // display role must never unlock a slot
	defaults := httpapi.DefaultRequestSlotRights(true)
	restricted := httpapi.DefaultRequestSlotRights(false)
	replay := errors.New("stored response")
	for _, tc := range []struct {
		name  string
		write httpapi.RequestWrite
		code  string
		auto  bool
	}{
		{"requester default", httpapi.RequestWrite{Operation: "createUserRequest", Target: &a, SlotRights: defaults}, "", false},
		{"manager other group", httpapi.RequestWrite{Operation: "createUserRequest", Target: &a, SlotRights: restricted}, "slot_not_requestable", false},
		{"manager own group", httpapi.RequestWrite{Operation: "createUserRequest", Target: &b, SlotRights: restricted}, "", true},
		{"no slot roles", httpapi.RequestWrite{Operation: "createUserRequest", Target: &b}, "slot_not_requestable", false},
		{"kind outside both assignments", httpapi.RequestWrite{Operation: "createUserRequest", Target: &outOfScope, SlotRights: restricted}, "not_found", false},
		{"bypass outside scope", httpapi.RequestWrite{Operation: "createUserRequest", Target: &a, SlotRights: defaults, BypassQuota: true}, "forbidden", false},
		{"bypass in scope", httpapi.RequestWrite{Operation: "createUserRequest", Target: &b, SlotRights: restricted, BypassQuota: true}, "", true},
		{"approval replacement outside scope", httpapi.RequestWrite{Operation: "approveUserRequest", Target: &b, Replacement: &a}, "not_found", false},
		{"approval missing", httpapi.RequestWrite{Operation: "approveUserRequest"}, "not_found", false},
		{"missing owner", httpapi.RequestWrite{Operation: "declineUserRequest", Target: &access.Target{Kind: "tv", LibraryGroups: []string{"B"}}}, "not_found", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookups := 0
			err := httpapi.WithAuthorizedRequestWrite(p, tc.write, func(auto bool) error {
				lookups++
				if auto != tc.auto {
					t.Errorf("auto=%v", auto)
				}
				return replay
			})
			if tc.code == "" {
				if lookups != 1 || err != replay {
					t.Fatalf("authorized work: %d, %v", lookups, err)
				}
			} else if lookups != 0 || requestProblemCode(t, err) != tc.code {
				t.Fatalf("unauthorized replay: %d, %v", lookups, err)
			}
		})
	}
	// Replaying a previously successful write after a credential cap changes
	// must not consult the saved response, even for an in-scope moderator.
	p.Cap = []string{"request:read"}
	if code := requestProblemCode(t, httpapi.WithAuthorizedRequestWrite(p, httpapi.RequestWrite{Operation: "approveUserRequest", Target: &b}, func(bool) error { t.Fatal("read-only credential reached replay"); return nil })); code != "forbidden" {
		t.Fatalf("capped decision: %s", code)
	}
	if code := requestProblemCode(t, httpapi.AuthorizeRequestRead(p, &outOfScope)); code != "not_found" {
		t.Fatal(code)
	}
	if code := requestProblemCode(t, httpapi.AuthorizeRequestRead(p, nil)); code != "not_found" {
		t.Fatal(code)
	}
}

func TestDraftRequestPrincipalAndAssignmentScope(t *testing.T) {
	target := &access.Target{Kind: "tv", OwnerID: "alice"}
	own := roleassignment.OwnershipOwn
	p := draftRequestPrincipal(&ent.RoleAssignment{Role: "manager", Ownership: &own})
	other := *target
	other.OwnerID = "other"
	if code := requestProblemCode(t, httpapi.AuthorizeRequestRead(p, &other)); code != "not_found" {
		t.Fatal(code)
	}
	// Creation has no persisted owner. Even an own-only assignment uses the
	// principal as requester, independently of an input target's owner.
	if err := httpapi.WithAuthorizedRequestWrite(p, httpapi.RequestWrite{Operation: "createUserRequest", Target: &other, SlotRights: httpapi.DefaultRequestSlotRights(true)}, func(bool) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if other.OwnerID != "other" {
		t.Fatal("mutated caller's target")
	}
	for _, tc := range []struct {
		p    access.Principal
		code string
	}{
		{access.Principal{}, "unauthenticated"},
		{access.Principal{UserID: "alice", Role: "owner", Grants: []string{"*"}}, "forbidden"},
		{access.Principal{UserID: "alice", TOTPEnrolmentRequired: true}, "totp_enrolment_required"},
	} {
		if code := requestProblemCode(t, httpapi.AuthorizeRequestRead(tc.p, target)); code != tc.code {
			t.Errorf("read returned %q, want %q", code, tc.code)
		}
		if _, err := httpapi.RequestReadScope(tc.p); requestProblemCode(t, err) != tc.code {
			t.Errorf("list: %v", err)
		}
	}
}
