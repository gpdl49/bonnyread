package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
)

func auditMetadata(ctx context.Context) identity.AuditMeta {
	meta := httpapi.RequestMetaFrom(ctx)
	return identity.AuditMeta(meta)
}

// AuditDenied records a request the authoriser refused (IAM-091).
func (app *App) AuditDenied(ctx context.Context, operation, permission string) error {
	return app.auditTransact.Denied(ctx, operation, permission)
}

func (app *App) ListAuditEvents(ctx context.Context, params gen.ListAuditEventsParams) (gen.AuditEvents, error) {
	return httpapi.ListAuditEvents(ctx, app.store.Catalog, params)
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
