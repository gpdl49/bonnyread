package registry

import (
	"context"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/plugins"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pluginkv"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
)

// reservedPrefix keys are host state (the cookie jar) and are not charged to
// the guest's quota.
const reservedPrefix = "bonny:"

// KV is the database-backed plugins.KVStore of one plug-in configuration,
// namespaced by (owner type, owner id) (PLT-147, plugin_kv).
type KV struct {
	Store     *store.Store
	OwnerType string
	OwnerID   string
	Now       func() time.Time
}

var _ plugins.KVStore = (*KV)(nil)

func (k *KV) now() time.Time {
	if k.Now != nil {
		return k.Now()
	}
	return time.Now()
}

func live(now int64) predicate.PluginKV {
	return pluginkv.Or(pluginkv.ExpiresAtMs(0), pluginkv.ExpiresAtMsGT(now))
}

func (k *KV) Get(ctx context.Context, key string) ([]byte, bool, error) {
	var value []byte
	found := false
	err := k.Store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.PluginKV.Query().
			Where(pluginkv.OwnerType(k.OwnerType), pluginkv.OwnerID(k.OwnerID), pluginkv.Key(key), live(k.now().UnixMilli())).
			Only(ctx)
		if err != nil {
			if ent.IsNotFound(err) {
				return nil
			}
			return err
		}
		value, found = row.Value, true
		return nil
	})
	return value, found, err
}

// Put upserts a key. With a positive quota it sums the live, non-reserved
// keys of the owner in the same write transaction, so concurrent writers on
// any node cannot exceed it.
func (k *KV) Put(ctx context.Context, key string, value []byte, expires time.Time, quota int64) error {
	var expiresMS int64
	if !expires.IsZero() {
		expiresMS = max(expires.UnixMilli(), 1)
	}
	return k.Store.Transact(ctx, func(tx *store.Tx) error {
		now := k.now().UnixMilli()
		if _, err := tx.Catalog.PluginKV.Delete().
			Where(pluginkv.OwnerType(k.OwnerType), pluginkv.OwnerID(k.OwnerID), pluginkv.ExpiresAtMsGT(0), pluginkv.ExpiresAtMsLTE(now)).
			Exec(ctx); err != nil {
			return err
		}
		if quota > 0 {
			rows, err := tx.Catalog.PluginKV.Query().
				Where(pluginkv.OwnerType(k.OwnerType), pluginkv.OwnerID(k.OwnerID), pluginkv.KeyNEQ(key)).
				Select(pluginkv.FieldKey, pluginkv.FieldValue).All(ctx)
			if err != nil {
				return err
			}
			used := int64(len(key) + len(value))
			for _, row := range rows {
				if !strings.HasPrefix(row.Key, reservedPrefix) {
					used += int64(len(row.Key) + len(row.Value))
				}
			}
			if used > quota {
				return plugins.ErrKVQuota
			}
		}
		updated, err := tx.Catalog.PluginKV.Update().
			Where(pluginkv.OwnerType(k.OwnerType), pluginkv.OwnerID(k.OwnerID), pluginkv.Key(key)).
			SetValue(value).SetExpiresAtMs(expiresMS).Save(ctx)
		if err != nil || updated > 0 {
			return err
		}
		return tx.Catalog.PluginKV.Create().SetOwnerType(k.OwnerType).SetOwnerID(k.OwnerID).
			SetKey(key).SetValue(value).SetExpiresAtMs(expiresMS).Exec(ctx)
	})
}

func (k *KV) Delete(ctx context.Context, key string) error {
	return k.Store.Transact(ctx, func(tx *store.Tx) error {
		_, err := tx.Catalog.PluginKV.Delete().
			Where(pluginkv.OwnerType(k.OwnerType), pluginkv.OwnerID(k.OwnerID), pluginkv.Key(key)).Exec(ctx)
		return err
	})
}

// DeleteOwner removes every key of a configuration, for example when the
// configuration is deleted.
func DeleteOwner(ctx context.Context, s *store.Store, ownerType, ownerID string) error {
	return s.Transact(ctx, func(tx *store.Tx) error {
		_, err := tx.Catalog.PluginKV.Delete().
			Where(pluginkv.OwnerType(ownerType), pluginkv.OwnerID(ownerID)).Exec(ctx)
		return err
	})
}
