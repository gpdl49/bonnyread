package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/notify"
)

// StagedNotificationBackend adds the request notification types to the
// first-live catalogs, with the same routes and permissions. cmd/bonnyread
// serves it through internal/requestapi.
type StagedNotificationBackend struct{ *App }

var _ httpapi.NotificationBackend = StagedNotificationBackend{}

func (b StagedNotificationBackend) ListNotificationEventTypes(ctx context.Context) (gen.NotificationEventTypeList, error) {
	return b.ListStagedNotificationEventTypes(ctx)
}

func (b StagedNotificationBackend) ListNotificationTemplates(ctx context.Context) (gen.NotificationTemplateCatalog, error) {
	return b.ListStagedNotificationTemplates(ctx)
}

func (b StagedNotificationBackend) PreviewNotificationTemplate(_ context.Context, input gen.NotificationTemplate) (gen.NotificationTemplatePreview, error) {
	return b.previewNotificationTemplate(input, notify.ValidateStagedTemplate)
}

func (b StagedNotificationBackend) GetNotificationTarget(ctx context.Context, id string) (gen.NotificationTarget, error) {
	return b.getNotificationTarget(ctx, id, true)
}

func (b StagedNotificationBackend) ListNotificationTargets(ctx context.Context, params gen.ListNotificationTargetsParams) (gen.NotificationTargetList, error) {
	return b.listNotificationTargets(ctx, params, true)
}

func (b StagedNotificationBackend) CreateNotificationTarget(ctx context.Context, input gen.NotificationTargetCreate, post httpapi.NotificationPost) (gen.NotificationTarget, bool, error) {
	return b.createNotificationTarget(ctx, input, post, true)
}

func (b StagedNotificationBackend) UpdateNotificationTarget(ctx context.Context, id, tag string, fields gen.NotificationTargetUpdate) (gen.NotificationTarget, error) {
	return b.updateNotificationTarget(ctx, id, tag, fields, true)
}
