package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/backup"
	backupservice "github.com/gpdl49/bonnyread/internal/platform/backup/service"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

const backupPermission = "system:manage"

func prepareBackups(ctx context.Context, config Config) (*backupservice.Config, error) {
	return backupservice.Prepare(ctx, config.StateDir, config.BackupDir, config.BackupPassphrase, config.NodeID, BuildVersion, config.BackupInterval, config.BackupUploadMaxBytes,
		func(ctx context.Context, directory string) error {
			var roots []string
			for _, path := range config.AdoptionRoots {
				if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
					roots = append(roots, path)
				}
			}
			adoption, err := libraryadoption.Open(ctx, roots, config.StateDir)
			if err != nil {
				return err
			}
			if err := adoption.CheckWrite(ctx, directory); err != nil {
				return fmt.Errorf("backup directory: %w", err)
			}
			return nil
		})
}

func checkBackupPermission(ctx context.Context) error {
	return httpapi.AccessProblem(access.Authorize(requestPrincipal(ctx), backupPermission, nil))
}

func (app *App) ListBackups(ctx context.Context) ([]backup.Entry, error) {
	if err := checkBackupPermission(ctx); err != nil {
		return nil, err
	}
	return app.backups.List()
}

func (app *App) OpenBackup(ctx context.Context, name string) (*os.File, error) {
	if err := checkBackupPermission(ctx); err != nil {
		return nil, err
	}
	file, err := app.backups.Open(name)
	return file, backupProblem(err)
}

func (app *App) DeleteBackup(ctx context.Context, name string) error {
	if err := checkBackupPermission(ctx); err != nil {
		return err
	}
	return backupProblem(app.backups.Delete(name))
}

func (app *App) StageBackup(ctx context.Context, name, passphrase string) error {
	if err := checkBackupPermission(ctx); err != nil {
		return err
	}
	return backupProblem(app.backups.Stage(ctx, name, passphrase))
}

func (app *App) QueueBackup(ctx context.Context, export, sanitised bool) (int64, error) {
	if err := checkBackupPermission(ctx); err != nil {
		return 0, err
	}
	id, err := app.backups.Queue(ctx, export, sanitised)
	return id, backupOperationProblem(err)
}

func (app *App) QueueBackupImport(ctx context.Context, source io.Reader, length int64, confirm bool) (int64, error) {
	if err := checkBackupPermission(ctx); err != nil {
		return 0, err
	}
	id, err := app.backups.QueueImport(ctx, source, length, confirm)
	return id, backupOperationProblem(err)
}

func (app *App) BackupJob(ctx context.Context, id int64) (httpapi.BackupJobStatus, error) {
	if err := checkBackupPermission(ctx); err != nil {
		return httpapi.BackupJobStatus{}, err
	}
	status, err := app.backups.Job(ctx, id)
	if err != nil {
		return httpapi.BackupJobStatus{}, backupOperationProblem(err)
	}
	return httpapi.BackupJobStatus{ID: strconv.FormatInt(status.ID, 10), State: workflow.JobState(status.State), Code: status.Code, Detail: status.Detail}, nil
}

func backupOperationProblem(err error) error {
	switch {
	case errors.Is(err, store.ErrExternalBackup):
		return problem(http.StatusConflict, "postgres_external_backup", err.Error())
	case errors.Is(err, backupservice.ErrJobNotFound):
		return problem(http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, backupservice.ErrUploadTooLarge):
		return problem(http.StatusRequestEntityTooLarge, "validation_failed", err.Error())
	case errors.Is(err, backupservice.ErrUploadIncomplete):
		return problem(http.StatusBadRequest, "validation_failed", err.Error())
	case errors.Is(err, backupservice.ErrUploadEmpty):
		return problem(http.StatusUnprocessableEntity, "validation_failed", err.Error())
	}
	return err
}

func backupProblem(err error) error {
	if errors.Is(err, store.ErrExternalBackup) {
		return backupOperationProblem(err)
	}
	if failure, ok := backupservice.ArchiveFailureOf(err); ok {
		status := http.StatusUnprocessableEntity
		switch failure.Code {
		case "conflict":
			status = http.StatusConflict
		case "not_found":
			status = http.StatusNotFound
		}
		return problem(status, failure.Code, failure.Detail)
	}
	return err
}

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
	row, err := backupservice.ReadSettings(ctx, app.store)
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
	err := app.credentials.UserChange(ctx, "settings:manage", func(tx *store.Tx, log *identity.AuditSink, actor *ent.User) error {
		row, before, err := backupservice.ReplaceSettings(ctx, tx, actor.ID, input.ExternalBackupAcknowledged)
		if err != nil {
			return err
		}
		result = app.backupSettingsBody(row)
		return log.Record(identity.AuditRecord{
			Action: "backup_settings.updated", Outcome: auditevent.OutcomeOk, TargetType: "backup_settings", TargetID: backupservice.SettingsID,
			Diff: map[string]any{
				"before": map[string]any{"externalBackupAcknowledged": before},
				"after":  map[string]any{"externalBackupAcknowledged": input.ExternalBackupAcknowledged},
			},
		})
	})
	return result, err
}
