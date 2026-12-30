package app

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

func TestResolveRequestQuota(t *testing.T) {
	finite := func(limit int64, days int) *request.Quota { return &request.Quota{Limit: &limit, Days: days} }
	weekly := finite(10, 7)
	zero := finite(0, 7)
	unlimited := &request.Quota{Days: 14}
	global := finite(3, 30)
	roles := map[string]request.Quota{"custom": *finite(6, 7), "requester": *finite(4, 7)}
	crossing := map[string]request.Quota{"custom": *finite(20, 30)}
	create := []string{"request:create"}
	role := func(name string) access.Assignment { return access.Assignment{Role: name, Grants: create} }
	requester, custom, member := role("requester"), role("custom"), role("member")
	rest := role("manager")
	rest.Kinds = []string{"music"}
	read := role("admin")
	read.Grants = []string{"request:read"}
	for _, tc := range []struct {
		name   string
		kind   slotdefinition.MediaKind
		roles  []access.Assignment
		cap    []string
		config quotaOverrides
		want   *request.Quota // nil expects an error
	}{
		{"movie default", "movie", []access.Assignment{requester}, nil, quotaOverrides{}, weekly},
		{"TV default with unrelated assignments", "tv", []access.Assignment{requester, rest, read}, nil, quotaOverrides{}, weekly},
		{"other kind default", "book", []access.Assignment{requester}, nil, quotaOverrides{}, &request.Quota{Days: 7}},
		{"custom inherits global", "tv", []access.Assignment{custom}, nil, quotaOverrides{Global: global}, global},
		{"other kind inherits global", "book", []access.Assignment{requester}, nil, quotaOverrides{Global: global}, global},
		{"built-in before global", "movie", []access.Assignment{requester}, nil, quotaOverrides{Global: global}, weekly},
		{"highest same window", "tv", []access.Assignment{custom, requester}, nil, quotaOverrides{Roles: roles, Global: global}, finite(6, 7)},
		{"user zero wins", "tv", []access.Assignment{member, requester}, nil, quotaOverrides{User: zero}, zero},
		{"user unlimited wins", "tv", []access.Assignment{requester}, nil, quotaOverrides{User: unlimited}, unlimited},
		{"role unlimited wins", "tv", []access.Assignment{requester}, nil, quotaOverrides{Roles: map[string]request.Quota{"requester": *unlimited}, Global: global}, unlimited},
		{"mask before overrides", "tv", []access.Assignment{member}, []string{"request:read"}, quotaOverrides{User: unlimited}, nil},
		{"removed kind is invalid", "adult", []access.Assignment{member}, nil, quotaOverrides{Global: global}, nil},
		{"display role only", "movie", nil, nil, quotaOverrides{User: unlimited}, nil},
		{"invalid kind", "radio", []access.Assignment{member}, nil, quotaOverrides{}, nil},
		{"invalid user", "tv", []access.Assignment{member}, nil, quotaOverrides{User: &request.Quota{}}, nil},
		{"invalid role", "tv", []access.Assignment{member, custom}, nil, quotaOverrides{Roles: map[string]request.Quota{"custom": *finite(-1, 7)}}, nil},
		{"window overflow", "book", []access.Assignment{requester}, nil, quotaOverrides{Global: finite(10, 107000)}, nil},
		{"crossing windows", "tv", []access.Assignment{requester, custom}, nil, quotaOverrides{Roles: crossing, Global: global}, nil},
		{"unlimited resolves crossing windows", "tv", []access.Assignment{requester, custom, member}, nil, quotaOverrides{Roles: crossing}, &request.Quota{Days: 7}},
		{"unlimited reporting windows differ", "tv", []access.Assignment{member, custom}, nil, quotaOverrides{Roles: map[string]request.Quota{"custom": *unlimited}}, nil},
		{"comparable windows", "tv", []access.Assignment{custom, requester}, nil, quotaOverrides{Roles: map[string]request.Quota{"custom": *finite(20, 5)}}, finite(20, 5)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := access.Principal{UserID: "alice", Role: "owner", Grants: create, Assignments: tc.roles, Cap: tc.cap}
			got, err := resolveRequestQuota(p, tc.kind, tc.config)
			if tc.want == nil {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil || got.Days != tc.want.Days || (got.Limit == nil) != (tc.want.Limit == nil) || (got.Limit != nil && *got.Limit != *tc.want.Limit) {
				t.Fatalf("got %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestResolveRequestSlotRights(t *testing.T) {
	create := []string{"request:create"}
	p := access.Principal{UserID: "alice", Role: "owner", Grants: create, Assignments: []access.Assignment{
		{Role: "requester", Grants: create},
		{Role: "member", Grants: create, LibraryGroups: []string{"C"}},
		{Role: "custom", Grants: create, LibraryGroups: []string{"A"}},
	}}
	for _, tc := range []struct {
		name, group string
		isDefault   bool
		config      httpapi.RequestSlotRights
		code        string
		auto        bool
	}{
		{"inherit default", "A", true, httpapi.RequestSlotRights{}, "", false},
		{"inherit other", "A", false, httpapi.RequestSlotRights{}, "slot_not_requestable", false},
		{"empty request list", "A", true, httpapi.RequestSlotRights{RequestableBy: []string{}}, "slot_not_requestable", false},
		{"custom role in group", "A", false, httpapi.RequestSlotRights{RequestableBy: []string{"custom"}, AutoApproveFor: []string{"custom"}}, "", true},
		{"custom role outside group", "B", false, httpapi.RequestSlotRights{RequestableBy: []string{"custom"}}, "slot_not_requestable", false},
		{"auto role outside group", "B", true, httpapi.RequestSlotRights{AutoApproveFor: []string{"custom"}}, "", false},
		{"member inherits auto list", "C", true, httpapi.RequestSlotRights{}, "", true},
		{"empty auto list", "C", true, httpapi.RequestSlotRights{AutoApproveFor: []string{}}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httpapi.RequestWrite{Operation: "createUserRequest", Target: &access.Target{Kind: "tv", LibraryGroups: []string{tc.group}}, SlotRights: resolveRequestSlotRights(tc.isDefault, tc.config)}
			called := false
			err := httpapi.WithAuthorizedRequestWrite(p, w, func(auto bool) error {
				called = true
				if auto != tc.auto {
					t.Fatalf("auto = %v", auto)
				}
				return nil
			})
			if code := requestProblemCode(t, err); code != tc.code || called != (tc.code == "") {
				t.Fatalf("code %q, called %v", code, called)
			}
		})
	}
}
