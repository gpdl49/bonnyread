package api

import (
	"context"
	"github.com/gpdl49/bonnyread/internal/platform/logging"
	"strings"
)

// CredentialKind is how a request authenticated (IAM-050).
type CredentialKind string

const (
	CredentialSession CredentialKind = "session"
	CredentialAPIKey  CredentialKind = "api_key"
	CredentialDevice  CredentialKind = "device"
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

// RequestMeta carries the request facts the audit log records (IAM-090).
type RequestMeta struct {
	RequestID string
	Operation string
	IP        string
	UserAgent string
	Principal Principal
}

// RequestMetaFrom returns the metadata of the API request that ctx belongs
// to. Fields are empty outside a request.
func RequestMetaFrom(ctx context.Context) RequestMeta {
	id := logging.RequestID(ctx)
	info, _ := ctx.Value(requestInfoKey).(requestInfo)
	return RequestMeta{RequestID: id, Operation: info.operation, IP: info.peer, UserAgent: info.userAgent, Principal: info.principal}
}

// WithPrincipal returns a context that carries p as the request principal,
// for backend calls made outside the HTTP handler (tests, CLI).
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	info, _ := ctx.Value(requestInfoKey).(requestInfo)
	info.principal = p
	return context.WithValue(logging.WithUserID(ctx, p.UserID), requestInfoKey, info)
}
