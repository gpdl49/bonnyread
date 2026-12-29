package notify

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (service *Service) AssignProxy(ctx context.Context, tx *store.Tx, row *ent.NotificationTarget) (*ent.NotificationTarget, error) {
	if err := settings.CheckRefs(ctx, tx.Catalog, row.ProxyID, nil); err != nil {
		return nil, err
	}
	update := row.Update().AddVersion(1).SetFailures(0).ClearDisabledUntil().SetLastError("")
	if row.ProxyID == nil {
		update.ClearProxyID()
	}
	saved, err := update.SetNillableProxyID(row.ProxyID).Save(ctx)
	if err != nil {
		return nil, err
	}
	if err := service.ClearIssue(ctx, tx, row.ID); err != nil {
		return nil, err
	}
	return saved, nil
}
