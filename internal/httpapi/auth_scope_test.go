package httpapi

import (
	"errors"
	"slices"
	"testing"
)

func scoped(grants []string, assignments ...Assignment) Principal {
	return Principal{UserID: "u1", Grants: grants, Assignments: assignments}
}

var viewerGrants = []string{"library:read", "discover:read", "request:read", "issue:read", "activity:read"}
var memberGrants = []string{"library:read", "library:execute:search", "request:create", "request:read", "request:update", "activity:read"}

func status(err error) int {
	if err == nil {
		return 200
	}
	var p *Problem
	if errors.As(err, &p) {
		return p.Status
	}
	return 500
}

func TestAuthorizeScopeResolution(t *testing.T) {
	movieA := &Target{Kind: KindMovie, LibraryGroups: []string{"A"}}
	movieB := &Target{Kind: KindMovie, LibraryGroups: []string{"B"}}
	movieAB := &Target{Kind: KindMovie, LibraryGroups: []string{"B", "A"}}
	movieNone := &Target{Kind: KindMovie}
	musicA := &Target{Kind: KindMusic, LibraryGroups: []string{"A"}}
	adultA := &Target{Kind: KindAdult, LibraryGroups: []string{"A"}}

	kindOnly := scoped(viewerGrants, Assignment{Grants: viewerGrants, Kinds: []string{KindMovie}})
	groupOnly := scoped(viewerGrants, Assignment{Grants: viewerGrants, LibraryGroups: []string{"A"}})
	both := scoped(viewerGrants, Assignment{Grants: viewerGrants, Kinds: []string{KindMusic}, LibraryGroups: []string{"A"}})
	union := scoped(viewerGrants,
		Assignment{Grants: viewerGrants, Kinds: []string{KindMusic}, LibraryGroups: []string{"A"}},
		Assignment{Grants: viewerGrants, Kinds: []string{KindMovie}, LibraryGroups: []string{"B"}})
	unscoped := scoped(viewerGrants, Assignment{Grants: viewerGrants})
	adult := scoped(viewerGrants, Assignment{Grants: viewerGrants, Adult: true, LibraryGroups: []string{"A"}})

	for _, tc := range []struct {
		name      string
		principal Principal
		target    *Target
		want      int
	}{
		{"kind-only in kind", kindOnly, movieB, 200},
		{"kind-only any group, also ungrouped rows", kindOnly, movieNone, 200},
		{"kind-only other kind", kindOnly, musicA, 404},
		{"group-only in group, any non-adult kind", groupOnly, musicA, 200},
		{"group-only other group", groupOnly, movieB, 404},
		{"group-only row in no group", groupOnly, movieNone, 404},
		{"group-only row in several groups", groupOnly, movieAB, 200},
		{"both dimensions match", both, musicA, 200},
		{"both: kind mismatch", both, movieA, 404},
		{"union: first assignment", union, musicA, 200},
		{"union: second assignment", union, movieB, 200},
		{"union: neither", union, movieA, 404},
		{"adult needs opt-in", unscoped, adultA, 404},
		{"adult opted in", adult, adultA, 200},
		{"adult opt-in keeps other kinds", adult, movieA, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := status(Authorize(tc.principal, "library:read", tc.target)); got != tc.want {
				t.Fatalf("Authorize = %d, want %d", got, tc.want)
			}
			if got := ScopeFilter(tc.principal, "library:read").Contains(*tc.target); got != (tc.want == 200) {
				t.Fatalf("ScopeFilter.Contains = %v, want %v", got, tc.want == 200)
			}
		})
	}
}

func TestAuthorizeDeniesVisibleTargetsAndHidesOthers(t *testing.T) {
	// Member (search) in group A, Viewer in group B.
	p := scoped(append(slices.Clone(memberGrants), viewerGrants...),
		Assignment{Grants: memberGrants, LibraryGroups: []string{"A"}},
		Assignment{Grants: viewerGrants, LibraryGroups: []string{"B"}})
	if err := Authorize(p, "library:execute:search", &Target{Kind: KindMovie, LibraryGroups: []string{"A"}}); err != nil {
		t.Fatalf("in-scope search: %v", err)
	}
	// Visible through the Viewer assignment, but not searchable there.
	err := Authorize(p, "library:execute:search", &Target{Kind: KindMovie, LibraryGroups: []string{"B"}})
	if p, ok := err.(*Problem); !ok || p.Status != 403 || p.Code != "forbidden" {
		t.Fatalf("visible, not granted: %v", err)
	}
	// Outside every assignment: indistinguishable from absent (API-021).
	err = Authorize(p, "library:execute:search", &Target{Kind: KindMovie, LibraryGroups: []string{"C"}})
	if p, ok := err.(*Problem); !ok || p.Status != 404 || p.Code != "not_found" {
		t.Fatalf("out of scope: %v", err)
	}
	// Unscoped resources ignore scope.
	if err := Authorize(p, "library:read", nil); err != nil {
		t.Fatalf("nil target: %v", err)
	}
	if got := status(Authorize(p, "user:read", &Target{Kind: KindMovie})); got != 403 {
		t.Fatalf("unscoped permission not held = %d", got)
	}
}

func TestAuthorizeAppliesCredentialCapAndOwnership(t *testing.T) {
	p := scoped(memberGrants, Assignment{Grants: memberGrants, LibraryGroups: []string{"A"}})
	p.Cap = []string{"library:read"}
	in := &Target{Kind: KindMovie, LibraryGroups: []string{"A"}}
	if got := status(Authorize(p, "library:execute:search", in)); got != 403 {
		t.Fatalf("capped search = %d, want 403", got)
	}
	if got := status(Authorize(p, "library:read", in)); got != 200 {
		t.Fatalf("capped read = %d", got)
	}
	own := scoped([]string{"request:read"}, Assignment{Grants: []string{"request:read"}, Ownership: OwnershipOwn})
	if got := status(Authorize(own, "request:read", &Target{Kind: KindMovie, OwnerID: "u1"})); got != 200 {
		t.Fatalf("own request = %d", got)
	}
	if got := status(Authorize(own, "request:read", &Target{Kind: KindMovie, OwnerID: "u2"})); got != 404 {
		t.Fatalf("other's request = %d, want 404", got)
	}
	// Ownership does not narrow resources without an owner dimension.
	library := scoped([]string{"library:read"}, Assignment{Grants: []string{"library:read"}, Ownership: OwnershipOwn})
	if got := status(Authorize(library, "library:read", &Target{Kind: KindMovie})); got != 200 {
		t.Fatalf("library with own ownership = %d", got)
	}
}

func TestScopeFilterLibraryGroups(t *testing.T) {
	p := scoped(viewerGrants,
		Assignment{Grants: viewerGrants, LibraryGroups: []string{"A"}},
		Assignment{Grants: viewerGrants, Kinds: []string{KindMusic}},
		Assignment{Grants: viewerGrants, Kinds: []string{KindMovie}, LibraryGroups: []string{"B", "A"}},
		Assignment{Grants: []string{"discover:read"}, Kinds: []string{KindMovie}})
	all, groups := ScopeFilter(p, "library:read").LibraryGroups(KindMovie)
	if all || !slices.Equal(groups, []string{"A", "B"}) {
		t.Fatalf("movie scope = %v %v", all, groups)
	}
	if all, _ := ScopeFilter(p, "library:read").LibraryGroups(KindMusic); !all {
		t.Fatal("music is unrestricted through the kind-only assignment")
	}
	if all, groups := ScopeFilter(p, "library:read").LibraryGroups(KindAdult); all || len(groups) != 0 {
		t.Fatalf("adult scope = %v %v", all, groups)
	}
	// Activity is scoped by kind only, so a group-scoped assignment covers
	// every movie download.
	if all, _ := ScopeFilter(p, "activity:read").LibraryGroups(KindMovie); !all {
		t.Fatal("activity ignores library groups")
	}
	if scope := ScopeFilter(p, "library:execute:search"); !scope.Empty() {
		t.Fatal("no assignment grants search")
	}
	// A principal without assignments (tests, CLI) holds its grants unscoped.
	if all, _ := ScopeFilter(Principal{UserID: "u", Grants: []string{"*"}}, "library:read").LibraryGroups(KindAdult); !all {
		t.Fatal("legacy principal is unscoped")
	}
	if !ScopeFilter(Principal{UserID: "u", Assignments: []Assignment{}}, "library:read").Empty() {
		t.Fatal("empty assignments grant nothing")
	}
}

func TestCanEverywhere(t *testing.T) {
	scopedOnly := scoped(viewerGrants, Assignment{Grants: viewerGrants, LibraryGroups: []string{"A"}})
	if scopedOnly.CanEverywhere("library:read") || !scopedOnly.Can("library:read") {
		t.Fatal("group-scoped grant counted as unscoped")
	}
	if scoped(viewerGrants, Assignment{Grants: viewerGrants, Kinds: []string{KindMovie}}).CanEverywhere("library:read") {
		t.Fatal("kind-scoped grant counted as unscoped")
	}
	mixed := scoped([]string{"library:read", "metrics:read"},
		Assignment{Grants: []string{"library:read"}, LibraryGroups: []string{"A"}},
		Assignment{Grants: []string{"library:read", "metrics:read"}})
	if !mixed.CanEverywhere("library:read") || !mixed.CanEverywhere("metrics:read") {
		t.Fatal("unscoped assignment not found")
	}
	// Unscoped resources need only the grant.
	admin := scoped([]string{"user:create"}, Assignment{Grants: []string{"user:create"}, LibraryGroups: []string{"A"}})
	if !admin.CanEverywhere("user:create") {
		t.Fatal("unscoped resource ignores the assignment scope")
	}
}
