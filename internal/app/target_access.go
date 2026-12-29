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

// authorizeTarget applies httpapi.Authorize for the request principal. A 404
// is returned as is; a 403 becomes an access.ScopeDenied for the caller to record.
func authorizeTarget(ctx context.Context, permission string, target access.Target) error {
	err := access.Authorize(requestPrincipal(ctx), permission, &target)
	var p *access.Denial
	if errors.As(err, &p) && p.Status == 403 {
		return &access.ScopeDenied{Permission: permission, Detail: p.Detail}
	}
	return httpapi.AccessProblem(err)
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

// recordRequestDenied audits a request permission denial and returns err
// unchanged, keeping its code. Call it after the transaction has rolled back:
// the audit entry needs its own.
func (app *App) recordRequestDenied(ctx context.Context, operation string, err error) error {
	var denied *httpapi.PermissionDenied
	if !errors.As(err, &denied) {
		return err
	}
	if err := app.AuditDenied(ctx, operation, denied.Permission); err != nil {
		return err
	}
	return err
}
