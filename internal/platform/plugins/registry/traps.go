package registry

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pluginkv"
)

// trapOwner namespaces failure records in plugin_kv. Configurations use
// their area's owner type, so the two never share rows.
const trapOwner = "plugin_trap"

// RecordTrap records one execution failure of a plug-in version and returns
// how many failures every node recorded for it within window, this one
// included, so auto-disable counts cluster-wide (PLT-151). Records expire
// with the window and are pruned here.
func (r *Registry) RecordTrap(ctx context.Context, versionID string, window time.Duration) (int, error) {
	now := r.now()
	var count int
	err := r.Store.Transact(ctx, func(tx *store.Tx) error {
		if _, err := tx.Catalog.PluginKV.Delete().Where(pluginkv.OwnerType(trapOwner), pluginkv.OwnerID(versionID),
			pluginkv.ExpiresAtMsLTE(now.UnixMilli())).Exec(ctx); err != nil {
			return err
		}
		if err := tx.Catalog.PluginKV.Create().SetOwnerType(trapOwner).SetOwnerID(versionID).SetKey(uuid.NewString()).
			SetValue([]byte{}).SetExpiresAtMs(now.Add(window).UnixMilli()).Exec(ctx); err != nil {
			return err
		}
		n, err := tx.Catalog.PluginKV.Query().Where(pluginkv.OwnerType(trapOwner), pluginkv.OwnerID(versionID),
			pluginkv.ExpiresAtMsGT(now.UnixMilli())).Count(ctx)
		count = n
		return err
	})
	return count, err
}

// ClearTraps forgets a version's failures, after it is auto-disabled or
// re-enabled.
func (r *Registry) ClearTraps(ctx context.Context, versionID string) error {
	_, err := r.Store.Catalog.PluginKV.Delete().Where(pluginkv.OwnerType(trapOwner), pluginkv.OwnerID(versionID)).Exec(ctx)
	return err
}
