package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
)

func (app *App) PreviewStagedNotificationTemplate(_ context.Context, input gen.NotificationTemplate) (gen.NotificationTemplatePreview, error) {
	return app.previewNotificationTemplate(input, notify.ValidateStagedTemplate)
}

func (app *App) GetStagedNotificationTarget(ctx context.Context, id string) (gen.NotificationTarget, error) {
	return app.getNotificationTarget(ctx, id, true)
}

func (app *App) ListStagedNotificationTargets(ctx context.Context, params gen.ListNotificationTargetsParams) (gen.NotificationTargetList, error) {
	return app.listNotificationTargets(ctx, params, true)
}

func (app *App) CreateStagedNotificationTarget(ctx context.Context, input gen.NotificationTargetCreate, post httpapi.NotificationPost) (gen.NotificationTarget, bool, error) {
	return app.createNotificationTarget(ctx, input, post, true)
}

func (app *App) UpdateStagedNotificationTarget(ctx context.Context, id, tag string, fields gen.NotificationTargetUpdate) (gen.NotificationTarget, error) {
	return app.updateNotificationTarget(ctx, id, tag, fields, true)
}
