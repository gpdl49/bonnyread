package api

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
)

func TestProbeRequestCreate(t *testing.T) {
	requester := func(groups ...string) access.Principal {
		grants := []string{"discover:read", "request:create", "request:read", "request:update"}
		return access.Principal{UserID: "u", Grants: grants, Assignments: []access.Assignment{{Role: "requester", LibraryGroups: groups, Grants: grants}}}
	}
	open := DefaultRequestSlotRights(true)
	closed := DefaultRequestSlotRights(false)
	placed := &access.Target{Kind: access.KindTV, LibraryGroups: []string{"tv"}}
	unplaced := &access.Target{Kind: access.KindTV}
	tvOnly := requester()
	tvOnly.Assignments[0].Kinds = []string{access.KindTV}
	for _, c := range []struct {
		name   string
		p      access.Principal
		target *access.Target
		rights RequestSlotRights
		want   RequestProbe
	}{
		{"unscoped, unplaced", requester(), unplaced, open, RequestCreatable},
		{"in group", requester("tv"), placed, open, RequestCreatable},
		{"other group", requester("other"), placed, open, RequestHidden},
		{"other group, closed slot", requester("other"), placed, closed, RequestHidden},
		{"group-scoped, unplaced", requester("tv"), unplaced, open, RequestHidden},
		{"absent", requester(), nil, open, RequestHidden},
		{"closed slot", requester("tv"), placed, closed, RequestSlotRefused},
		{"movie target", requester(), &access.Target{Kind: access.KindMovie}, open, RequestCreatable},
		{"movie outside TV scope", tvOnly, &access.Target{Kind: access.KindMovie}, open, RequestHidden},
	} {
		got, err := ProbeRequestCreate(c.p, c.target, c.rights)
		if err != nil || got != c.want {
			t.Errorf("%s: %v, %v; want %v", c.name, got, err, c.want)
		}
	}
}

func TestAuthorizeDiscover(t *testing.T) {
	grants := []string{"discover:read", "request:create"}
	movies := access.Principal{UserID: "u", Grants: grants, Assignments: []access.Assignment{{Role: "requester", Kinds: []string{access.KindMovie}, Grants: grants}}}
	if err := AuthorizeDiscover(movies, access.KindMovie); err != nil {
		t.Fatal(err)
	}
	for _, check := range []func() error{
		func() error { return AuthorizeDiscover(movies, access.KindTV) },
		func() error { return AuthorizeRequestHandoff(movies, access.KindTV) },
	} {
		if denied, ok := check().(*PermissionDenied); !ok || denied.Status != 403 {
			t.Fatalf("kind outside scope: %v", check())
		}
	}
	if err := AuthorizeDiscover(access.Principal{}, access.KindTV); err == nil || err.(*Problem).Status != 401 {
		t.Fatalf("anonymous: %v", err)
	}
}
