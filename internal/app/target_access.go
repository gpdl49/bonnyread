package app

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
)

func requestPrincipal(ctx context.Context) access.Principal { return httpapi.RequestPrincipal(ctx) }
func authorizeTarget(ctx context.Context, permission string, target access.Target) error {
	return httpapi.AuthorizeTarget(ctx, permission, target)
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
