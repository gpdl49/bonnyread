package httpapi

import "testing"

func TestProbeRequestCreate(t *testing.T) {
	requester := func(groups ...string) Principal {
		grants := []string{"discover:read", "request:create", "request:read", "request:update"}
		return Principal{UserID: "u", Grants: grants, Assignments: []Assignment{{Role: "requester", LibraryGroups: groups, Grants: grants}}}
	}
	open := DefaultRequestSlotRights(true)
	closed := DefaultRequestSlotRights(false)
	placed := &Target{Kind: KindTV, LibraryGroups: []string{"tv"}}
	unplaced := &Target{Kind: KindTV}
	tvOnly := requester()
	tvOnly.Assignments[0].Kinds = []string{KindTV}
	for _, c := range []struct {
		name   string
		p      Principal
		target *Target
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
		{"movie target", requester(), &Target{Kind: KindMovie}, open, RequestCreatable},
		{"movie outside TV scope", tvOnly, &Target{Kind: KindMovie}, open, RequestHidden},
	} {
		got, err := ProbeRequestCreate(c.p, c.target, c.rights)
		if err != nil || got != c.want {
			t.Errorf("%s: %v, %v; want %v", c.name, got, err, c.want)
		}
	}
}

func TestAuthorizeDiscover(t *testing.T) {
	grants := []string{"discover:read", "request:create"}
	movies := Principal{UserID: "u", Grants: grants, Assignments: []Assignment{{Role: "requester", Kinds: []string{KindMovie}, Grants: grants}}}
	if err := AuthorizeDiscover(movies, KindMovie); err != nil {
		t.Fatal(err)
	}
	for _, check := range []func() error{
		func() error { return AuthorizeDiscover(movies, KindTV) },
		func() error { return AuthorizeRequestHandoff(movies, KindTV) },
	} {
		if denied, ok := check().(*PermissionDenied); !ok || denied.Status != 403 {
			t.Fatalf("kind outside scope: %v", check())
		}
	}
	if err := AuthorizeDiscover(Principal{}, KindTV); err == nil || err.(*Problem).Status != 401 {
		t.Fatalf("anonymous: %v", err)
	}
}
