package notify

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
)

func DeliveryQuery(ctx context.Context, catalog *ent.Client, target string) (*ent.NotificationDeliveryQuery, error) {
	recent, err := RecentFinishedDeliveries(ctx, catalog, target)
	if err != nil {
		return nil, err
	}
	query := catalog.NotificationDelivery.Query().Where(notificationdelivery.TargetID(target),
		notificationdelivery.Or(notificationdelivery.FinishedAtIsNil(), notificationdelivery.IDIn(recent...)))
	return query, nil
}
