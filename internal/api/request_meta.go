package api

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/logging"
)

// RequestMeta carries the request facts the audit log records (IAM-090).
type RequestMeta struct {
	RequestID string
	Operation string
	IP        string
	UserAgent string
	Principal access.Principal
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
func WithPrincipal(ctx context.Context, p access.Principal) context.Context {
	info, _ := ctx.Value(requestInfoKey).(requestInfo)
	info.principal = p
	return context.WithValue(logging.WithUserID(ctx, p.UserID), requestInfoKey, info)
}

// AccessProblem translates an access decision for the HTTP boundary.
func AccessProblem(err error) error {
	if denial, ok := errors.AsType[*access.Denial](err); ok {
		return &Problem{Status: denial.Status, Code: denial.Code, Detail: denial.Detail}
	}
	return err
}

func AuditMetadata(ctx context.Context) identity.AuditMeta {
	meta := RequestMetaFrom(ctx)
	return identity.AuditMeta(meta)
}

// RequestPrincipal is the principal of the API request ctx belongs to. Calls
// without one (no HTTP request) have no permissions, so scope checks fail
// closed.
func RequestPrincipal(ctx context.Context) access.Principal {
	principal := RequestMetaFrom(ctx).Principal
	if !principal.Authenticated() {
		principal.Assignments = []access.Assignment{}
		principal.Grants = nil
	}
	return principal
}

// AuthorizeTarget applies the request principal to an already-resolved target.
func AuthorizeTarget(ctx context.Context, permission string, target access.Target) error {
	return AccessProblem(access.AuthorizeMutation(RequestPrincipal(ctx), permission, target))
}
