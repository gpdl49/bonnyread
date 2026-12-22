package httpapi

import (
	"slices"
)

// Media kinds of a scope (IAM-065). KindAdult is never part of an
// assignment's kind list; it is opted into with Assignment.Adult (IAM-066).
const (
	KindTV    = "tv"
	KindMovie = "movie"
	KindMusic = "music"
	KindBook  = "book"
	KindAdult = "adult"
	KindComic = "comic"
)

// Ownership values of an assignment (IAM-063).
const (
	OwnershipAny = "any"
	OwnershipOwn = "own"
)

// Assignment is one role assignment of the principal with its permission
// grants and scope (IAM-063). Kinds empty means every media kind except
// adult; adult content is in scope only when Adult is set. LibraryGroups
// empty means every library group. Ownership "own" limits request and issue
// targets to the principal's own rows.
type Assignment struct {
	ID            int
	Role          string
	Source        string
	Grants        []string
	Kinds         []string
	Adult         bool
	LibraryGroups []string
	Ownership     string
}

// Target describes a scoped row for Authorize (IAM-060, IAM-064): its media
// kind, the library groups of its RootFolder(s) and its owner, where the
// resource has one. A row whose RootFolder is in no group has no
// LibraryGroups and is only in scope of assignments for every group.
type Target struct {
	Kind          string
	LibraryGroups []string
	OwnerID       string
	// RequiresUnscopedOwner is set for operations that grant host execution.
	RequiresUnscopedOwner bool
}

// scopeDimensions lists which scope dimensions apply to each scoped resource
// (IAM-062). Resources not listed are unscoped and ignore scope.
var scopeDimensions = map[string]struct{ kind, group, owner bool }{
	"library":  {kind: true, group: true},
	"request":  {kind: true, group: true, owner: true},
	"issue":    {kind: true, owner: true},
	"discover": {kind: true},
	"activity": {kind: true},
}

// Scoped reports whether resource permissions of perm depend on scope.
func Scoped(perm string) bool {
	resource, _, _ := splitPermission(perm)
	_, ok := scopeDimensions[resource]
	return ok
}

// assignments returns the principal's assignments. A principal built
// without assignments (tests, CLI) holds its Grants in one unscoped
// assignment.
func (p Principal) assignments() []Assignment {
	if p.Assignments != nil {
		return p.Assignments
	}
	return []Assignment{{Grants: p.Grants, Adult: true}}
}

// HasUnscopedOwnerAssignment checks for a single Owner assignment with the
// full default scope. A wildcard grant or a displayed role is insufficient.
func (p Principal) HasUnscopedOwnerAssignment() bool {
	return p.Authenticated() && slices.ContainsFunc(p.Assignments, func(a Assignment) bool {
		return a.Role == "owner" && a.Adult && len(a.Kinds) == 0 && len(a.LibraryGroups) == 0 && a.Ownership == ""
	})
}

// grants reports whether the assignment, narrowed by the credential cap,
// holds perm.
func (p Principal) grants(a Assignment, perm string) bool {
	return Allows(a.Grants, perm) && (p.Cap == nil || Allows(p.Cap, perm))
}

func (a Assignment) coversKind(kind string) bool {
	if kind == KindAdult {
		return a.Adult
	}
	return len(a.Kinds) == 0 || slices.Contains(a.Kinds, kind)
}

func (a Assignment) coversGroups(groups []string) bool {
	if len(a.LibraryGroups) == 0 {
		return true
	}
	for _, group := range groups {
		if slices.Contains(a.LibraryGroups, group) {
			return true
		}
	}
	return false
}

// contains reports whether target t of resource is inside the assignment's
// scope for principal userID (IAM-063).
func (a Assignment) contains(resource string, t Target, userID string) bool {
	dims, scoped := scopeDimensions[resource]
	if !scoped {
		return true
	}
	if dims.kind && !a.coversKind(t.Kind) {
		return false
	}
	if dims.group && !a.coversGroups(t.LibraryGroups) {
		return false
	}
	if dims.owner && a.Ownership == OwnershipOwn && (t.OwnerID == "" || t.OwnerID != userID) {
		return false
	}
	return true
}

// Authorize is the single authorisation entry point for one target
// (IAM-060, F4 step 4). A nil target, or a permission on an unscoped
// resource, checks the permission alone. For a scoped target it succeeds if
// any assignment both grants perm and contains the target. Otherwise it
// returns 403 forbidden when the target is visible to the principal (some
// assignment containing it grants `<resource>:read`) and 404 not_found when
// it is not, so rows outside the caller's scope are indistinguishable from
// absent ones (IAM-064, API-021).
func Authorize(p Principal, perm string, t *Target) error {
	resource, _, _ := splitPermission(perm)
	if t != nil && t.RequiresUnscopedOwner && !p.HasUnscopedOwnerAssignment() {
		return &Problem{Status: 403, Code: "forbidden", Detail: "This operation requires an unscoped Owner assignment."}
	}
	if t == nil || !Scoped(perm) {
		if p.Can(perm) {
			return nil
		}
		return &Problem{Status: 403, Code: "forbidden", Detail: "The credential does not grant this operation."}
	}
	visible := false
	read := resource + ":read"
	for _, a := range p.assignments() {
		if p.grants(a, perm) && a.forPermission(perm).contains(resource, *t, p.UserID) {
			return nil
		}
		visible = visible || (p.grants(a, read) && a.forPermission(read).contains(resource, *t, p.UserID))
	}
	if visible {
		return &Problem{Status: 403, Code: "forbidden", Detail: "The credential does not grant this operation on this resource."}
	}
	return &Problem{Status: 404, Code: "not_found", Detail: "Not found."}
}

// CanWithin reports whether the principal holds perm in one assignment whose
// scope contains all of scope s, on the dimensions that apply to perm's
// resource, so it may hand perm within s to another principal such as a
// service account without exceeding its own scope (IAM-074). Unscoped
// resources need only the grant. A scope covered only by the union of
// several assignments is not accepted.
func (p Principal) CanWithin(perm string, s Assignment) bool {
	if !Scoped(perm) {
		return p.Can(perm)
	}
	resource, _, _ := splitPermission(perm)
	for _, a := range p.assignments() {
		if p.grants(a, perm) && a.forPermission(perm).covers(resource, s) {
			return true
		}
	}
	return false
}

// covers reports whether every target of resource in scope s is also in a's
// scope.
func (a Assignment) covers(resource string, s Assignment) bool {
	dims := scopeDimensions[resource]
	subset := func(outer, inner []string) bool {
		if len(outer) == 0 {
			return true
		}
		if len(inner) == 0 {
			return false
		}
		for _, value := range inner {
			if !slices.Contains(outer, value) {
				return false
			}
		}
		return true
	}
	if dims.kind && (!subset(a.Kinds, s.Kinds) || (s.Adult && !a.Adult)) {
		return false
	}
	if dims.group && !subset(a.LibraryGroups, s.LibraryGroups) {
		return false
	}
	return !dims.owner || a.Ownership != OwnershipOwn || s.Ownership == OwnershipOwn
}

// Scope is the result of ScopeFilter: the scopes in which the principal
// holds a permission. Backends turn it into a query predicate, so lists and
// their cursors only ever contain rows in scope (IAM-060).
type Scope struct {
	resource string
	userID   string
	rules    []Assignment
}

// ScopeFilter returns the scope in which the principal holds perm, the
// union over its assignments that grant it (IAM-063). For an unscoped
// resource the scope is everything if the principal holds perm at all.
func ScopeFilter(p Principal, perm string) Scope {
	resource, _, _ := splitPermission(perm)
	scope := Scope{resource: resource, userID: p.UserID}
	for _, a := range p.assignments() {
		if p.grants(a, perm) {
			scope.rules = append(scope.rules, a.forPermission(perm))
		}
	}
	return scope
}

// Empty reports that no row is in scope.
func (s Scope) Empty() bool { return len(s.rules) == 0 }

// Contains reports whether the target is in scope.
func (s Scope) Contains(t Target) bool {
	for _, a := range s.rules {
		if a.contains(s.resource, t, s.userID) {
			return true
		}
	}
	return false
}

// LibraryGroups describes the scope for rows of one media kind: all reports
// that every row of the kind is in scope, otherwise groups lists the library
// groups whose rows are (none when the kind is out of scope). Ownership is
// not considered; use Contains for owned resources.
func (s Scope) LibraryGroups(kind string) (all bool, groups []string) {
	dims, scoped := scopeDimensions[s.resource]
	for _, a := range s.rules {
		if scoped && dims.kind && !a.coversKind(kind) {
			continue
		}
		if !scoped || !dims.group || len(a.LibraryGroups) == 0 {
			return true, nil
		}
		for _, group := range a.LibraryGroups {
			if !slices.Contains(groups, group) {
				groups = append(groups, group)
			}
		}
	}
	return false, groups
}
