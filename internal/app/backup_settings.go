package app

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

const backupSettingsID = "backup"

func (app *App) backupSettingsBody(row *ent.BackupSettings) gen.BackupSettings {
	version, required := 1, app.store.IsPostgres()
	body := gen.BackupSettings{Version: &version, ExternalBackupRequired: &required}
	if row != nil {
		version = row.Version
		if at := row.ExternalBackupAcknowledgedAt; at != nil {
			utc := at.UTC()
			body.ExternalBackupAcknowledged, body.ExternalBackupAcknowledgedAt = true, &utc
		}
	}
	return body
}

func (app *App) GetBackupSettings(ctx context.Context) (gen.BackupSettings, error) {
	row, err := app.store.Catalog.BackupSettings.Get(ctx, backupSettingsID)
	if ent.IsNotFound(err) {
		return app.backupSettingsBody(nil), nil
	}
	if err != nil {
		return gen.BackupSettings{}, err
	}
	return app.backupSettingsBody(row), nil
}

// ReplaceBackupSettings records or withdraws the external-backup
// acknowledgement. Repeating the current value keeps the original time and
// actor.
func (app *App) ReplaceBackupSettings(ctx context.Context, input gen.BackupSettingsInput) (gen.BackupSettings, error) {
	var result gen.BackupSettings
	err := app.userChange(ctx, "settings:manage", func(tx *store.Tx, log *auditLog, actor *ent.User) error {
		row, err := tx.Catalog.BackupSettings.Get(ctx, backupSettingsID)
		if ent.IsNotFound(err) {
			row, err = tx.Catalog.BackupSettings.Create().SetID(backupSettingsID).Save(ctx)
		}
		if err != nil {
			return err
		}
		before := row.ExternalBackupAcknowledgedAt != nil
		if before != input.ExternalBackupAcknowledged {
			update := row.Update().AddVersion(1)
			if input.ExternalBackupAcknowledged {
				update.SetExternalBackupAcknowledgedAt(time.Now().UTC()).SetExternalBackupAcknowledgedBy(actor.ID)
			} else {
				update.ClearExternalBackupAcknowledgedAt().ClearExternalBackupAcknowledgedBy()
			}
			if row, err = update.Save(ctx); err != nil {
				return err
			}
			if err := tx.Publish(ctx, "settings", health.BackupSettingsChanged,
				map[string]any{"type": health.BackupSettingsChanged}); err != nil {
				return err
			}
		}
		result = app.backupSettingsBody(row)
		return log.record(auditRecord{
			action: "backup_settings.updated", outcome: auditevent.OutcomeOk, targetType: "backup_settings", targetID: backupSettingsID,
			diff: map[string]any{
				"before": map[string]any{"externalBackupAcknowledged": before},
				"after":  map[string]any{"externalBackupAcknowledged": input.ExternalBackupAcknowledged},
			},
		})
	})
	return result, err
}

// externalBackupAcknowledged is read by the platform.no_external_backup check.
func (app *App) externalBackupAcknowledged(ctx context.Context) (bool, error) {
	row, err := app.store.Catalog.BackupSettings.Get(ctx, backupSettingsID)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return row.ExternalBackupAcknowledgedAt != nil, nil
}
