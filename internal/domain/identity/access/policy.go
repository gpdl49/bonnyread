package access

import (
	"maps"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// roleGrants is the built-in permission matrix of IAM-071. Each role
// assignment applies its role's grants within the assignment's scope
// (IAM-063, auth_scopes.go); own/any ownership is a property of the
// assignment, not of individual grants.
var roleGrants = map[user.Role][]string{
	user.RoleOwner: {"*"},
	user.RoleAdmin: {
		"library:*", "discover:read", "request:*", "issue:*", "activity:*",
		"indexer:*", "download_client:*", "media_management:*", "import_list:*", "subtitle:*", "notification:*", "media_server:*",
		"profile:*", "user:*", "role:read", "auth_settings:read", "credential:*", "system:*", "metrics:read", "audit:read",
		"settings:read", "settings:manage",
	},
	user.RoleManager: {
		"library:*", "discover:read", "request:*", "issue:*", "activity:*",
		"indexer:read", "download_client:read", "media_management:read", "import_list:read", "subtitle:read", "notification:read", "media_server:read",
		"profile:*", "system:read:health", "system:read:jobs",
	},
	user.RoleMember: {
		"library:read", "library:execute:search", "discover:read", "request:create", "request:read", "request:update",
		"issue:create", "issue:read", "activity:read", "system:read:health",
	},
	user.RoleRequester: {"discover:read", "request:create", "request:read", "request:update", "issue:create", "issue:read"},
	user.RoleViewer:    {"library:read", "discover:read", "request:read", "issue:read", "activity:read"},
	user.RoleService:   {},
}

// permissionResources is the IAM-062 vocabulary plus `settings`, which the
// settings preview operation declares.
var permissionResources = map[string]bool{
	"library": true, "request": true, "issue": true, "discover": true, "activity": true, "indexer": true,
	"download_client": true, "profile": true, "media_management": true, "import_list": true, "subtitle": true,
	"notification": true, "media_server": true, "user": true, "role": true, "credential": true, "auth_settings": true,
	"system": true, "metrics": true, "audit": true, "settings": true,
}

var permissionActions = map[string]bool{
	"read": true, "create": true, "update": true, "delete": true, "execute": true, "approve": true, "manage": true, "*": true,
}

// permissionFacets lists the facets of IAM-061.
var permissionFacets = map[string]map[string]bool{
	"library:execute": {"search": true, "grab": true, "import": true, "rename": true},
	"system:read":     {"health": true, "jobs": true, "logs": true},
	"activity:update": {"processing": true},
}

// ValidPermission reports whether perm is in the resource × action × facet
// vocabulary (IAM-061, IAM-062, API-032).
func ValidPermission(perm string) bool {
	parts := strings.Split(perm, ":")
	if len(parts) < 2 || len(parts) > 3 || !permissionResources[parts[0]] || !permissionActions[parts[1]] {
		return false
	}
	return len(parts) == 2 || permissionFacets[parts[0]+":"+parts[1]][parts[2]]
}

// roleGrantsFor is the permission set of role for u: the built-in matrix, or
// the ticked permissions for the Service role (IAM-071, IAM-074).
func roleGrantsFor(u *ent.User, role user.Role) []string {
	if role == user.RoleService {
		return u.Permissions
	}
	return roleGrants[role]
}

// ScopedAssignments converts assignment rows to the authoriser's form and
// returns the union of their grants (IAM-063).
func ScopedAssignments(u *ent.User, rows []*ent.RoleAssignment) ([]Assignment, []string) {
	assignments := make([]Assignment, 0, len(rows))
	grants := []string{}
	for _, row := range rows {
		role := user.Role(row.Role)
		a := Assignment{
			ID: row.ID, Role: string(role), Source: string(row.Source), Grants: slices.Clone(roleGrantsFor(u, role)),
			Kinds: slices.Clone(row.Kinds), LibraryGroups: slices.Clone(row.LibraryGroups),
		}
		if row.Ownership != nil {
			a.Ownership = string(*row.Ownership)
		}
		assignments = append(assignments, a)
		for _, grant := range a.Grants {
			if !slices.Contains(grants, grant) {
				grants = append(grants, grant)
			}
		}
	}
	return assignments, grants
}

// BuiltinRoles returns the roles in the built-in permission matrix.
func BuiltinRoles() []user.Role { return slices.Sorted(maps.Keys(roleGrants)) }

// RoleAllows reports whether a built-in role grants the permission.
func RoleAllows(role user.Role, permission string) bool {
	return Allows(roleGrants[role], permission)
}
