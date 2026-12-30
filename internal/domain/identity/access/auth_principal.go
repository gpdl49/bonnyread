package access

import (
	"strings"
)

// CredentialKind is how a request authenticated (IAM-050).
type CredentialKind string

const (
	CredentialSession     CredentialKind = "session"
	CredentialAPIKey      CredentialKind = "api_key"
	CredentialDevice      CredentialKind = "device"
	CredentialForwardAuth CredentialKind = "forward_auth"
)

// Principal is the authenticated subject of a request: a user plus the
// credential it presented. The backend resolves it; the authoriser in this
// package is the only place that checks it against operation permissions
// (IAM-007, IAM-060).
type Principal struct {
	UserID   string
	Username string
	Kind     string // human | service
	Role     string
	// Grants are the user's effective permission grants, the union over
	// Assignments regardless of scope; "*" grants all. The route authoriser
	// checks them; Authorize and ScopeFilter apply each assignment's scope.
	Grants []string
	// Assignments are the user's role assignments with their scopes
	// (IAM-063). Nil means Grants apply unscoped.
	Assignments []Assignment
	// Cap narrows Grants for API keys (IAM-054); nil means no cap.
	Cap            []string
	CredentialKind CredentialKind
	CredentialID   string
	// TOTPEnrolmentRequired limits the principal to operations marked
	// x-allowed-before-totp (IAM-024).
	TOTPEnrolmentRequired bool
}

// Authenticated reports whether the backend resolved a user.
func (p Principal) Authenticated() bool { return p.UserID != "" }

// Can reports whether the principal holds permission perm, a
// resource:action[:facet] string, in at least one scope. The route
// authoriser uses it before the target is known; operations on scoped rows
// then call Authorize or ScopeFilter.
func (p Principal) Can(perm string) bool {
	return Allows(p.Grants, perm) && (p.Cap == nil || Allows(p.Cap, perm))
}

// Allows reports whether any grant covers perm. A grant without a facet
// covers every facet; an action "*" covers every action of its resource; "*"
// covers everything. A requested "resource:*" is covered only by a grant of
// the whole resource.
func Allows(grants []string, perm string) bool {
	resource, action, facet := splitPermission(perm)
	for _, grant := range grants {
		if grant == "*" {
			return true
		}
		gr, ga, gf := splitPermission(grant)
		if gr != resource || (ga != "*" && ga != action) || (gf != "" && gf != facet) {
			continue
		}
		return true
	}
	return false
}

func splitPermission(perm string) (resource, action, facet string) {
	resource, rest, _ := strings.Cut(perm, ":")
	action, facet, _ = strings.Cut(rest, ":")
	return resource, action, facet
}
