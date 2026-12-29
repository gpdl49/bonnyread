package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type JobStatus struct {
	ID           int64
	State        rivertype.JobState
	Code, Detail string
}

type Args struct {
	Action           string `json:"action"`
	Sanitised        bool   `json:"sanitised,omitempty"`
	ConfirmSanitised bool   `json:"confirm_sanitised,omitempty"`
	Upload           string `json:"upload,omitempty"`
}

func (Args) Kind() string { return "backup_archive" }

type backupWorker struct {
	river.WorkerDefaults[Args]
	service *Service
}

func (backupWorker) Timeout(*river.Job[Args]) time.Duration { return 30 * time.Minute }

func (service *Service) Queue(ctx context.Context, export, sanitised bool) (int64, error) {
	if !export && service.store.IsPostgres() {
		return 0, store.ErrExternalBackup
	}
	if export {
		return service.Enqueue(ctx, Args{Action: "export", Sanitised: sanitised})
	}
	return service.Enqueue(ctx, Args{Action: "manual"})
}

func (service *Service) Enqueue(ctx context.Context, args Args) (int64, error) {
	result, err := service.store.Queue.Insert(ctx, args, nil)
	if err != nil {
		return 0, err
	}
	return result.Job.ID, nil
}

func (service *Service) Job(ctx context.Context, id int64) (JobStatus, error) {
	job, err := service.store.Queue.JobGet(ctx, id)
	if errors.Is(err, rivertype.ErrNotFound) || (err == nil && job.Kind != (Args{}).Kind()) {
		return JobStatus{}, ErrJobNotFound
	}
	if err != nil {
		return JobStatus{}, err
	}
	status := JobStatus{ID: id, State: job.State}
	if (status.State == rivertype.JobStateDiscarded || status.State == rivertype.JobStateCancelled) && len(job.Errors) > 0 {
		last := job.Errors[len(job.Errors)-1].Error
		for _, candidate := range []error{backup.ErrSanitisedConfirmation, backup.ErrEncryptedArchive, backup.ErrRestorePending,
			backup.ErrCorruptArchive, backup.ErrSchemaTooNew, backup.ErrSchemaUnknown} {
			p, _ := ArchiveFailureOf(candidate)
			if strings.Contains(last, p.Detail) {
				status.Detail, status.Code = p.Detail, p.Code
				break
			}
		}
	}
	return status, nil
}

func (worker *backupWorker) Work(ctx context.Context, job *river.Job[Args]) error {
	service := worker.service
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.store.IsPostgres() && job.Args.Action != "export" {
		return river.JobCancel(store.ErrExternalBackup)
	}
	if job.Args.Action == "import" {
		return service.runBackupImport(ctx, job.Args)
	}
	meta, err := service.backupMeta(ctx, job.CreatedAt)
	if err != nil {
		return err
	}
	name := backupJobFilename(job.Args, job.ID, job.CreatedAt, service.config.interval, meta.Passphrase != "", service.config.version)
	destination := filepath.Join(service.config.directory, name)
	err = service.checkWrite(ctx, destination)
	if err != nil {
		return err
	}
	switch job.Args.Action {
	case "scheduled", "manual":
		meta.Kind = backup.Kind(job.Args.Action)
		if job.Args.Action == "scheduled" {
			previous, err := backup.List(service.config.directory)
			if err != nil {
				return err
			}
			slot := backup.BackupSlot(job.CreatedAt, service.config.interval)
			for _, entry := range previous {
				if entry.Kind == backup.KindScheduled && entry.CreatedAt.Equal(slot) {
					return backup.Prune(service.config.directory, backup.KindScheduled, backup.ScheduledRetention)
				}
			}
		}
		err = backup.CreatePhysicalSQLite(ctx, service.store.State.DB, destination, meta)
	case "export":
		engine := backup.DialectSQLite
		if service.store.IsPostgres() {
			engine = backup.DialectPostgres
		}
		_, err = backup.ExportLogical(ctx, service.store.State.DB, destination, backup.LogicalOptions{
			Meta: meta, Dialect: engine, Sanitised: job.Args.Sanitised,
		})
	default:
		return river.JobCancel(errors.New("unknown backup action"))
	}
	if err != nil && !errors.Is(err, backup.ErrExists) {
		return err
	}
	if job.Args.Action == "scheduled" {
		return backup.Prune(service.config.directory, backup.KindScheduled, backup.ScheduledRetention)
	}
	return nil
}

func backupJobFilename(args Args, id int64, at time.Time, interval time.Duration, encrypted bool, version string) string {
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
		return backup.ManagedFilename("bonnyread-"+version, at, nonce, encrypted)
	}
}

func (service *Service) backupMeta(ctx context.Context, now time.Time) (backup.Meta, error) {
	version, err := backup.CurrentSchemaVersion(ctx, service.store.State.DB)
	return backup.Meta{
		SchemaVersion: version, AppVersion: service.config.version, Node: service.config.node,
		Passphrase: service.config.passphrase, CreatedAt: now,
	}, err
}

func (service *Service) runBackupImport(ctx context.Context, args Args) error {
	if filepath.Base(args.Upload) != args.Upload || !strings.HasPrefix(args.Upload, ".backup-upload-") {
		return river.JobCancel(errors.New("invalid upload reference"))
	}
	path := filepath.Join(service.stateDir(), args.Upload)
	if backup.RestorePendingFrom(service.stateDir(), args.Upload) {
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
	options := backup.LogicalOptions{Meta: backup.Meta{AppVersion: service.config.version, Node: service.config.node, Passphrase: service.config.passphrase}, ConfirmSanitised: args.ConfirmSanitised}
	if _, _, err := store.StageLogicalImport(ctx, service.stateDir(), file, options, true, args.Upload); err != nil {
		if p, ok := ArchiveFailureOf(err); ok {
			_ = os.Remove(path)
			return river.JobCancel(errors.New(p.Detail))
		}
		return err
	}
	return os.Remove(path)
}

// CleanSpools runs under the state-directory writer lock before workers
// start. Keep uploads still referenced by durable import jobs after a crash.
func (service *Service) CleanSpools(ctx context.Context) error {
	entries, err := os.ReadDir(service.stateDir())
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(service.stateDir(), name)
		switch {
		case strings.HasPrefix(name, ".logical-import-"):
			if err := os.RemoveAll(path); err != nil {
				return err
			}
		case strings.HasPrefix(name, ".backup-upload-"):
			var queued bool
			query := `SELECT EXISTS(SELECT 1 FROM river_job WHERE kind=? AND json_extract(args,'$.upload')=?
				AND state NOT IN ('completed', 'cancelled', 'discarded'))`
			if service.store.IsPostgres() {
				query = `SELECT EXISTS(SELECT 1 FROM river_job WHERE kind=$1 AND args->>'upload'=$2
					AND state NOT IN ('completed', 'cancelled', 'discarded'))`
			}
			if err := service.store.State.DB.QueryRowContext(ctx, query, (Args{}).Kind(), name).Scan(&queued); err != nil {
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
