package requestadapter

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// StagedNotificationsBackend supplies the published request and issue
// notification catalogs and the shared notification operations.
type StagedNotificationsBackend interface {
	ListStagedNotificationEventTypes(ctx context.Context) (gen.NotificationEventTypeList, error)
	ListStagedNotificationTemplates(ctx context.Context) (gen.NotificationTemplateCatalog, error)
	PreviewStagedNotificationTemplate(ctx context.Context, input gen.NotificationTemplate) (gen.NotificationTemplatePreview, error)
	GetStagedNotificationTarget(ctx context.Context, id string) (gen.NotificationTarget, error)
	ListStagedNotificationTargets(ctx context.Context, params gen.ListNotificationTargetsParams) (gen.NotificationTargetList, error)
	CreateStagedNotificationTarget(ctx context.Context, input gen.NotificationTargetCreate, post httpapi.NotificationPost) (gen.NotificationTarget, bool, error)
	UpdateStagedNotificationTarget(ctx context.Context, id, tag string, fields gen.NotificationTargetUpdate) (gen.NotificationTarget, error)
	DeleteNotificationTarget(context.Context, string, string) error
	ListNotificationDeliveries(context.Context, string, gen.ListNotificationDeliveriesParams) (gen.NotificationDeliveryList, error)
	TestNotificationTarget(context.Context, string, httpapi.NotificationPost) (gen.NotificationDelivery, bool, error)
}

type stagedNotifications struct{ StagedNotificationsBackend }

var _ httpapi.NotificationBackend = stagedNotifications{}

func (b stagedNotifications) ListNotificationEventTypes(ctx context.Context) (gen.NotificationEventTypeList, error) {
	return b.ListStagedNotificationEventTypes(ctx)
}

func (b stagedNotifications) ListNotificationTemplates(ctx context.Context) (gen.NotificationTemplateCatalog, error) {
	return b.ListStagedNotificationTemplates(ctx)
}

func (b stagedNotifications) PreviewNotificationTemplate(ctx context.Context, input gen.NotificationTemplate) (gen.NotificationTemplatePreview, error) {
	return b.PreviewStagedNotificationTemplate(ctx, input)
}

func (b stagedNotifications) GetNotificationTarget(ctx context.Context, id string) (gen.NotificationTarget, error) {
	return b.GetStagedNotificationTarget(ctx, id)
}

func (b stagedNotifications) ListNotificationTargets(ctx context.Context, params gen.ListNotificationTargetsParams) (gen.NotificationTargetList, error) {
	return b.ListStagedNotificationTargets(ctx, params)
}

func (b stagedNotifications) CreateNotificationTarget(ctx context.Context, input gen.NotificationTargetCreate, post httpapi.NotificationPost) (gen.NotificationTarget, bool, error) {
	return b.CreateStagedNotificationTarget(ctx, input, post)
}

func (b stagedNotifications) UpdateNotificationTarget(ctx context.Context, id, tag string, fields gen.NotificationTargetUpdate) (gen.NotificationTarget, error) {
	return b.UpdateStagedNotificationTarget(ctx, id, tag, fields)
}
