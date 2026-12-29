package service

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

const SettingsID = "backup"

func ReadSettings(ctx context.Context, db *store.Store) (*ent.BackupSettings, error) {
	row, err := db.Catalog.BackupSettings.Get(ctx, SettingsID)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return row, err
}

func ReplaceSettings(ctx context.Context, tx *store.Tx, actorID string, acknowledged bool) (*ent.BackupSettings, bool, error) {
	row, err := tx.Catalog.BackupSettings.Get(ctx, SettingsID)
	if ent.IsNotFound(err) {
		row, err = tx.Catalog.BackupSettings.Create().SetID(SettingsID).Save(ctx)
	}
	if err != nil {
		return nil, false, err
	}
	before := row.ExternalBackupAcknowledgedAt != nil
	if before != acknowledged {
		update := row.Update().AddVersion(1)
		if acknowledged {
			update.SetExternalBackupAcknowledgedAt(time.Now().UTC()).SetExternalBackupAcknowledgedBy(actorID)
		} else {
			update.ClearExternalBackupAcknowledgedAt().ClearExternalBackupAcknowledgedBy()
		}
		if row, err = update.Save(ctx); err != nil {
			return nil, false, err
		}
		if err := tx.Publish(ctx, "settings", health.BackupSettingsChanged,
			map[string]any{"type": health.BackupSettingsChanged}); err != nil {
			return nil, false, err
		}
	}
	return row, before, nil
}

func ExternalBackupAcknowledged(ctx context.Context, db *store.Store) (bool, error) {
	row, err := ReadSettings(ctx, db)
	return row != nil && row.ExternalBackupAcknowledgedAt != nil, err
}
