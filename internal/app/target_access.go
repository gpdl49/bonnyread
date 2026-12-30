package app

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
)

// requestPrincipal is the principal of the API request ctx belongs to. Calls
// without one (no HTTP request) have no permissions, so scope checks fail
// closed.
func requestPrincipal(ctx context.Context) access.Principal {
	principal := httpapi.RequestMetaFrom(ctx).Principal
	if !principal.Authenticated() {
		principal.Assignments = []access.Assignment{}
		principal.Grants = nil
	}
	return principal
}

// authorizeTarget applies the request principal to an already-resolved target.
func authorizeTarget(ctx context.Context, permission string, target access.Target) error {
	return httpapi.AccessProblem(access.AuthorizeMutation(requestPrincipal(ctx), permission, target))
}

// recordScopeDenied turns an access.ScopeDenied into an audited 403 (IAM-091).
func (app *App) recordScopeDenied(ctx context.Context, err error) error {
	var denied *access.ScopeDenied
	if !errors.As(err, &denied) {
		return err
	}
	if err := app.AuditDenied(ctx, httpapi.RequestMetaFrom(ctx).Operation, denied.Permission); err != nil {
		return err
	}
	return problem(403, "forbidden", denied.Detail)
}
