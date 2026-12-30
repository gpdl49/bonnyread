package request

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

func TestResolveRequestQuota(t *testing.T) {
	finite := func(limit int64, days int) *request.Quota { return &request.Quota{Limit: &limit, Days: days} }
	off := &request.Quota{Days: 7}
	zero := finite(0, 7)
	unlimited := &request.Quota{Days: 14}
	global := finite(3, 30)
	roles := map[string]request.Quota{"custom": *finite(6, 7), "requester": *finite(4, 7)}
	crossing := map[string]request.Quota{"custom": *finite(20, 30), "requester": *finite(10, 7)}
	create := []string{"request:create"}
	role := func(name string) access.Assignment { return access.Assignment{Role: name, Grants: create} }
	requester, custom, member := role("requester"), role("custom"), role("member")
	rest := role("manager")
	rest.Kinds = []string{"music"}
	read := role("admin")
	read.Grants = []string{"request:read"}
	for _, name := range []string{"owner", "admin", "manager", "member", "requester", "service"} {
		t.Run("unlimited by default/"+name, func(t *testing.T) {
			p := access.Principal{UserID: "alice", Assignments: []access.Assignment{role(name)}}
			for _, kind := range []slotdefinition.MediaKind{"movie", "tv", "music", "book", "comic"} {
				got, err := ResolveRequestQuota(p, kind, repo.RequestQuotaOverrides{})
				if err != nil || got != *off {
					t.Errorf("%s: got %+v, %v; want %+v", kind, got, err, *off)
				}
			}
		})
	}
	for _, tc := range []struct {
		name   string
		kind   slotdefinition.MediaKind
		roles  []access.Assignment
		cap    []string
		config repo.RequestQuotaOverrides
		want   *request.Quota // nil expects an error
	}{
		{"movie default", "movie", []access.Assignment{requester}, nil, repo.RequestQuotaOverrides{}, off},
		{"TV default with unrelated assignments", "tv", []access.Assignment{requester, rest, read}, nil, repo.RequestQuotaOverrides{}, off},
		{"other kind default", "book", []access.Assignment{requester}, nil, repo.RequestQuotaOverrides{}, off},
		{"custom inherits global", "tv", []access.Assignment{custom}, nil, repo.RequestQuotaOverrides{Global: global}, global},
		{"other kind inherits global", "book", []access.Assignment{requester}, nil, repo.RequestQuotaOverrides{Global: global}, global},
		{"Requester inherits global", "movie", []access.Assignment{requester}, nil, repo.RequestQuotaOverrides{Global: global}, global},
		{"unconfigured roles inherit global", "tv", []access.Assignment{requester, member, role("owner")}, nil, repo.RequestQuotaOverrides{Global: global}, global},
		{"unconfigured roles do not compete with a configured role", "tv", []access.Assignment{requester, member, role("owner")}, nil, repo.RequestQuotaOverrides{Roles: roles, Global: global}, finite(4, 7)},
		{"highest same window", "tv", []access.Assignment{custom, requester}, nil, repo.RequestQuotaOverrides{Roles: roles, Global: global}, finite(6, 7)},
		{"user zero wins", "tv", []access.Assignment{member, requester}, nil, repo.RequestQuotaOverrides{User: zero}, zero},
		{"user unlimited wins", "tv", []access.Assignment{requester}, nil, repo.RequestQuotaOverrides{User: unlimited}, unlimited},
		{"role unlimited wins", "tv", []access.Assignment{requester}, nil, repo.RequestQuotaOverrides{Roles: map[string]request.Quota{"requester": *unlimited}, Global: global}, unlimited},
		{"mask before overrides", "tv", []access.Assignment{member}, []string{"request:read"}, repo.RequestQuotaOverrides{User: unlimited}, nil},
		{"removed kind is invalid", "adult", []access.Assignment{member}, nil, repo.RequestQuotaOverrides{Global: global}, nil},
		{"viewer has no create grants", "tv", []access.Assignment{{Role: "viewer"}}, nil, repo.RequestQuotaOverrides{}, nil},
		{"display role only", "movie", nil, nil, repo.RequestQuotaOverrides{User: unlimited}, nil},
		{"invalid kind", "radio", []access.Assignment{member}, nil, repo.RequestQuotaOverrides{}, nil},
		{"invalid user", "tv", []access.Assignment{member}, nil, repo.RequestQuotaOverrides{User: &request.Quota{}}, nil},
		{"invalid role", "tv", []access.Assignment{member, custom}, nil, repo.RequestQuotaOverrides{Roles: map[string]request.Quota{"custom": *finite(-1, 7)}}, nil},
		{"window overflow", "book", []access.Assignment{requester}, nil, repo.RequestQuotaOverrides{Global: finite(10, 107000)}, nil},
		{"crossing windows", "tv", []access.Assignment{requester, custom}, nil, repo.RequestQuotaOverrides{Roles: crossing, Global: global}, nil},
		{"unlimited resolves crossing windows", "tv", []access.Assignment{requester, custom, member}, nil, repo.RequestQuotaOverrides{Roles: map[string]request.Quota{"custom": crossing["custom"], "requester": crossing["requester"], "member": *unlimited}}, unlimited},
		{"unlimited reporting windows differ", "tv", []access.Assignment{member, custom}, nil, repo.RequestQuotaOverrides{Roles: map[string]request.Quota{"custom": *unlimited, "member": *off}}, nil},
		{"comparable windows", "tv", []access.Assignment{custom, requester}, nil, repo.RequestQuotaOverrides{Roles: map[string]request.Quota{"custom": *finite(20, 5), "requester": *finite(10, 7)}}, finite(20, 5)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := access.Principal{UserID: "alice", Role: "owner", Grants: create, Assignments: tc.roles, Cap: tc.cap}
			got, err := ResolveRequestQuota(p, tc.kind, tc.config)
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
		config      RequestSlotRights
		code        string
		auto        bool
	}{
		{"inherit default", "A", true, RequestSlotRights{}, "", false},
		{"inherit other", "A", false, RequestSlotRights{}, "slot_not_requestable", false},
		{"empty request list", "A", true, RequestSlotRights{RequestableBy: []string{}}, "slot_not_requestable", false},
		{"custom role in group", "A", false, RequestSlotRights{RequestableBy: []string{"custom"}, AutoApproveFor: []string{"custom"}}, "", true},
		{"custom role outside group", "B", false, RequestSlotRights{RequestableBy: []string{"custom"}}, "slot_not_requestable", false},
		{"auto role outside group", "B", true, RequestSlotRights{AutoApproveFor: []string{"custom"}}, "", false},
		{"member inherits auto list", "C", true, RequestSlotRights{}, "", true},
		{"empty auto list", "C", true, RequestSlotRights{AutoApproveFor: []string{}}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := RequestWrite{Operation: "createUserRequest", Target: &access.Target{Kind: "tv", LibraryGroups: []string{tc.group}}, SlotRights: ResolveRequestSlotRights(tc.isDefault, tc.config)}
			auto, err := AuthorizeRequestWrite(p, w)
			var code string
			if err != nil {
				denied, ok := err.(*PermissionDenied)
				if !ok {
					t.Fatal(err)
				}
				code = denied.Code
			}
			if code != tc.code || auto != tc.auto {
				t.Fatalf("code %q, auto %v", code, auto)
			}
		})
	}
}
