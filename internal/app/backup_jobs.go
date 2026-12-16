package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
)

type backupArgs struct {
	Action           string `json:"action"`
	Sanitised        bool   `json:"sanitised,omitempty"`
	ConfirmSanitised bool   `json:"confirm_sanitised,omitempty"`
	Upload           string `json:"upload,omitempty"`
}

func (backupArgs) Kind() string { return "backup_archive" }

type backupWorker struct {
	river.WorkerDefaults[backupArgs]
	app *App
}

func (backupWorker) Timeout(*river.Job[backupArgs]) time.Duration { return 30 * time.Minute }

type backupSchedule time.Duration

func (interval backupSchedule) Next(now time.Time) time.Time {
	return backup.BackupSlot(now, time.Duration(interval)).Add(time.Duration(interval))
}

func (app *App) scheduleBackups() {
	if app.store.IsPostgres() {
		return // PostgreSQL physical backups are operator-managed.
	}
	app.store.Queue.PeriodicJobs().Add(river.NewPeriodicJob(backupSchedule(app.backups.interval),
		func() (river.JobArgs, *river.InsertOpts) {
			return backupArgs{Action: "scheduled"}, nil
		}, &river.PeriodicJobOpts{RunOnStart: true}))
}

func (app *App) QueueBackup(ctx context.Context, export, sanitised bool) (int64, error) {
	if !export && app.store.IsPostgres() {
		if err := checkBackupPermission(ctx); err != nil {
			return 0, err
		}
		return 0, backupProblem(store.ErrExternalBackup)
	}
	if err := checkBackupPermission(ctx); err != nil {
		return 0, err
	}
	if export {
		return app.enqueueBackup(ctx, backupArgs{Action: "export", Sanitised: sanitised})
	}
	return app.enqueueBackup(ctx, backupArgs{Action: "manual"})
}

func (app *App) enqueueBackup(ctx context.Context, args backupArgs) (int64, error) {
	result, err := app.store.Queue.Insert(ctx, args, nil)
	if err != nil {
		return 0, err
	}
	return result.Job.ID, nil
}

func (app *App) BackupJob(ctx context.Context, id int64) (httpapi.BackupJobStatus, error) {
	if err := checkBackupPermission(ctx); err != nil {
		return httpapi.BackupJobStatus{}, err
	}
	job, err := app.store.Queue.JobGet(ctx, id)
	if errors.Is(err, rivertype.ErrNotFound) || (err == nil && job.Kind != (backupArgs{}).Kind()) {
		return httpapi.BackupJobStatus{}, problem(404, "not_found", "Backup job not found.")
	}
	if err != nil {
		return httpapi.BackupJobStatus{}, err
	}
	status := httpapi.BackupJobStatus{ID: strconv.FormatInt(id, 10), State: appJobState(job.State)}
	if (status.State == "failed" || status.State == "cancelled") && len(job.Errors) > 0 {
		last := job.Errors[len(job.Errors)-1].Error
		for _, candidate := range []error{backup.ErrSanitisedConfirmation, backup.ErrEncryptedArchive, backup.ErrRestorePending,
			backup.ErrCorruptArchive, backup.ErrSchemaTooNew, backup.ErrSchemaUnknown} {
			p := backupProblem(candidate).(*httpapi.Problem)
			if strings.Contains(last, p.Detail) {
				status.Detail, status.Code = p.Detail, p.Code
				break
			}
		}
	}
	return status, nil
}

func (worker *backupWorker) Work(ctx context.Context, job *river.Job[backupArgs]) error {
	app := worker.app
	app.backups.mu.Lock()
	defer app.backups.mu.Unlock()
	if app.store.IsPostgres() && job.Args.Action != "export" {
		return river.JobCancel(store.ErrExternalBackup)
	}
	if job.Args.Action == "import" {
		return app.runBackupImport(ctx, job.Args)
	}
	meta, err := app.backupMeta(ctx, job.CreatedAt)
	if err != nil {
		return err
	}
	name := backupJobFilename(job.Args, job.ID, job.CreatedAt, app.backups.interval, meta.Passphrase != "")
	destination := filepath.Join(app.backups.directory, name)
	app.rootMu.RLock()
	err = app.adoption.CheckWrite(ctx, destination)
	app.rootMu.RUnlock()
	if err != nil {
		return err
	}
	switch job.Args.Action {
	case "scheduled", "manual":
		meta.Kind = backup.Kind(job.Args.Action)
		if job.Args.Action == "scheduled" {
			previous, err := backup.List(app.backups.directory)
			if err != nil {
				return err
			}
			slot := backup.BackupSlot(job.CreatedAt, app.backups.interval)
			for _, entry := range previous {
				if entry.Kind == backup.KindScheduled && entry.CreatedAt.Equal(slot) {
					return backup.Prune(app.backups.directory, backup.KindScheduled, backup.ScheduledRetention)
				}
			}
		}
		err = backup.CreatePhysicalSQLite(ctx, app.store.State.DB, destination, meta)
	case "export":
		engine := backup.DialectSQLite
		if app.store.IsPostgres() {
			engine = backup.DialectPostgres
		}
		_, err = backup.ExportLogical(ctx, app.store.State.DB, destination, backup.LogicalOptions{
			Meta: meta, Dialect: engine, Sanitised: job.Args.Sanitised,
		})
	default:
		return river.JobCancel(errors.New("unknown backup action"))
	}
	if err != nil && !errors.Is(err, backup.ErrExists) {
		return err
	}
	if job.Args.Action == "scheduled" {
		return backup.Prune(app.backups.directory, backup.KindScheduled, backup.ScheduledRetention)
	}
	return nil
}

func backupJobFilename(args backupArgs, id int64, at time.Time, interval time.Duration, encrypted bool) string {
	nonce := fmt.Sprintf("%016x", id)
	switch args.Action {
	case "scheduled":
		return backup.ManagedFilename("scheduled", backup.BackupSlot(at, interval), "", encrypted)
	case "export":
		prefix := "export"
		if args.Sanitised {
			prefix += "-sanitised-reenter-secrets"
		}
		return backup.ManagedFilename(prefix, at, nonce, encrypted)
	default:
		return backup.ManagedFilename("bonnyread-"+BuildVersion, at, nonce, encrypted)
	}
}

func (app *App) backupMeta(ctx context.Context, now time.Time) (backup.Meta, error) {
	version, err := backup.CurrentSchemaVersion(ctx, app.store.State.DB)
	return backup.Meta{
		SchemaVersion: version, AppVersion: BuildVersion, Node: app.backups.node,
		Passphrase: app.backups.passphrase, CreatedAt: now,
	}, err
}

func (app *App) runBackupImport(ctx context.Context, args backupArgs) error {
	if filepath.Base(args.Upload) != args.Upload || !strings.HasPrefix(args.Upload, ".backup-upload-") {
		return river.JobCancel(errors.New("invalid upload reference"))
	}
	path := filepath.Join(app.stateDir, args.Upload)
	if backup.RestorePendingFrom(app.stateDir, args.Upload) {
		_ = os.Remove(path)
		return nil
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return river.JobCancel(errors.New("the uploaded archive is no longer available"))
	}
	if err != nil {
		return err
	}
	defer file.Close()
	options := backup.LogicalOptions{Meta: backup.Meta{AppVersion: BuildVersion, Node: app.backups.node, Passphrase: app.backups.passphrase}, ConfirmSanitised: args.ConfirmSanitised}
	if _, _, err := store.StageLogicalImport(ctx, app.stateDir, file, options, true, args.Upload); err != nil {
		var p *httpapi.Problem
		if errors.As(backupProblem(err), &p) {
			_ = os.Remove(path)
			return river.JobCancel(errors.New(p.Detail))
		}
		return err
	}
	return os.Remove(path)
}

// cleanBackupSpools runs under the state-directory writer lock before workers
// start. Keep uploads still referenced by durable import jobs after a crash.
func (app *App) cleanBackupSpools(ctx context.Context) error {
	entries, err := os.ReadDir(app.stateDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(app.stateDir, name)
		switch {
		case strings.HasPrefix(name, ".logical-import-"):
			if err := os.RemoveAll(path); err != nil {
				return err
			}
		case strings.HasPrefix(name, ".backup-upload-"):
			var queued bool
			query := `SELECT EXISTS(SELECT 1 FROM river_job WHERE kind=? AND json_extract(args,'$.upload')=?
				AND state NOT IN ('completed', 'cancelled', 'discarded'))`
			if app.store.IsPostgres() {
				query = `SELECT EXISTS(SELECT 1 FROM river_job WHERE kind=$1 AND args->>'upload'=$2
					AND state NOT IN ('completed', 'cancelled', 'discarded'))`
			}
			if err := app.store.State.DB.QueryRowContext(ctx, query, (backupArgs{}).Kind(), name).Scan(&queued); err != nil {
				return err
			}
			if !queued {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
		}
	}
	return nil
}

// recoverSanitisedOwner re-enters one existing Owner credential from the
// local bootstrap file. The empty legacy byte fields mark a sanitised catalog.
func (app *App) recoverSanitisedOwner(ctx context.Context, name, passwordFile string) error {
	server, err := app.store.Catalog.Server.Query().Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil
		}
		return err
	}
	if len(server.OwnerHash) != 0 || len(server.OwnerSalt) != 0 {
		return nil
	}
	if name == "" || passwordFile == "" {
		return errors.New("sanitised import requires the username of an enabled Owner and BOOTSTRAP_OWNER_PASSWORD_FILE")
	}
	data, err := os.ReadFile(passwordFile)
	if err != nil {
		return errors.New("could not read the Owner password file for the sanitised import")
	}
	password := strings.TrimRight(string(data), "\r\n")
	if err := checkOfflinePasswordPolicy(password); err != nil {
		return fmt.Errorf("sanitised import: %w", err)
	}
	var salt [16]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return err
	}
	hash := hashPassword(password, salt[:])
	phc := encodePHC(salt[:], hash, argonMemory, argonTime, argonThreads)
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		var owner string
		err := tx.SQL.QueryRowContext(ctx, store.Bind(tx.IsPostgres(), `SELECT u.id FROM users u JOIN role_assignments r ON r.user_id=u.id
			WHERE u.username_folded=? AND u.kind='human' AND NOT u.disabled AND r.role='owner'`), foldUsername(name)).Scan(&owner)
		if err != nil {
			return fmt.Errorf("sanitised import requires the username of an enabled Owner: %w", err)
		}
		if _, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), "UPDATE users SET password_hash=?, principal_version=principal_version+1 WHERE id=?"), phc, owner); err != nil {
			return err
		}
		_, err = tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), "UPDATE servers SET owner_salt=?, owner_hash=? WHERE id=?"), salt[:], hash, server.ID)
		return err
	})
}
