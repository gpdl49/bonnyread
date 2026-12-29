package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

const backupPermission = "system:manage"

type backupService struct {
	mu          sync.Mutex
	directory   string
	interval    time.Duration
	passphrase  string
	node        string
	uploadLimit int64
}

func setupBackups(ctx context.Context, config Config) (*backupService, error) {
	service := &backupService{
		directory: config.BackupDir, interval: config.BackupInterval,
		passphrase: config.BackupPassphrase, node: config.NodeID, uploadLimit: config.BackupUploadMaxBytes,
	}
	if service.interval == 0 {
		service.interval = backup.DefaultInterval
	}
	if service.interval < time.Minute || service.interval%time.Second != 0 {
		return nil, errors.New("backup interval must be a whole number of seconds and at least one minute")
	}
	if service.uploadLimit == 0 {
		service.uploadLimit = backup.DefaultMaxDatabaseBytes
	}
	if service.uploadLimit < 0 || service.uploadLimit > 1<<40 {
		return nil, errors.New("backup import limit must be a positive byte count up to 1 TiB")
	}
	if service.node == "" {
		service.node = "local"
	}
	if service.directory == "" {
		service.directory = backup.BackupsDir(config.StateDir)
	}
	directory, err := filepath.Abs(service.directory)
	if err != nil {
		return nil, err
	}
	service.directory = directory
	var roots []string
	for _, path := range config.AdoptionRoots {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			roots = append(roots, path)
		}
	}
	adoption, err := libraryadoption.Open(ctx, roots, config.StateDir)
	if err != nil {
		return nil, err
	}
	if err := adoption.CheckWrite(ctx, directory); err != nil {
		return nil, fmt.Errorf("backup directory: %w", err)
	}
	return service, nil
}

func (service *backupService) storeOptions() store.BackupOptions {
	return store.BackupOptions{
		Directory: service.directory, AppVersion: BuildVersion, Node: service.node, Passphrase: service.passphrase,
	}
}

func checkBackupPermission(ctx context.Context) error {
	return httpapi.Authorize(requestPrincipal(ctx), backupPermission, nil)
}

func (app *App) ListBackups(ctx context.Context) ([]backup.Entry, error) {
	if err := checkBackupPermission(ctx); err != nil {
		return nil, err
	}
	return backup.List(app.backups.directory)
}

func (app *App) OpenBackup(ctx context.Context, name string) (*os.File, error) {
	if err := checkBackupPermission(ctx); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(app.backups.directory)
	if err != nil {
		return nil, backupProblem(err)
	}
	defer root.Close()
	if err := checkBackupFile(root, name); err != nil {
		return nil, backupProblem(err)
	}
	file, err := root.Open(name)
	return file, backupProblem(err)
}

func checkBackupFile(root *os.Root, name string) error {
	if !backup.ManagedName(name) {
		return os.ErrNotExist
	}
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return os.ErrNotExist
	}
	return nil
}

func (app *App) DeleteBackup(ctx context.Context, name string) error {
	if err := checkBackupPermission(ctx); err != nil {
		return err
	}
	app.backups.mu.Lock()
	defer app.backups.mu.Unlock()
	root, err := os.OpenRoot(app.backups.directory)
	if err != nil {
		return backupProblem(err)
	}
	defer root.Close()
	if err := checkBackupFile(root, name); err != nil {
		return backupProblem(err)
	}
	return backupProblem(root.Remove(name))
}

func (app *App) StageBackup(ctx context.Context, name, passphrase string) error {
	if err := checkBackupPermission(ctx); err != nil {
		return err
	}
	if app.store.IsPostgres() {
		return backupProblem(store.ErrExternalBackup)
	}
	app.backups.mu.Lock()
	defer app.backups.mu.Unlock()
	root, err := os.OpenRoot(app.backups.directory)
	if err != nil {
		return backupProblem(err)
	}
	defer root.Close()
	if err := checkBackupFile(root, name); err != nil {
		return backupProblem(err)
	}
	if passphrase == "" {
		passphrase = app.backups.passphrase
	}
	versions, err := store.SchemaVersions()
	if err != nil {
		return err
	}
	_, err = backup.StageRestoreWhileOpen(ctx, backup.StageOptions{
		StateDir: app.stateDir, Archive: filepath.Join(app.backups.directory, name), Passphrase: passphrase, SchemaVersions: versions,
	})
	return backupProblem(err)
}

func backupProblem(err error) error {
	if errors.Is(err, store.ErrExternalBackup) {
		return problem(http.StatusConflict, "postgres_external_backup", err.Error())
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return problem(http.StatusNotFound, "not_found", "Backup archive not found.")
	case errors.Is(err, backup.ErrEncryptedArchive):
		return problem(422, "validation_failed", "The archive requires a valid passphrase.")
	case errors.Is(err, backup.ErrSanitisedConfirmation):
		return problem(422, "validation_failed", "Confirm that credentials must be re-entered after import.")
	case errors.Is(err, backup.ErrRestorePending):
		return problem(409, "conflict", "A database restore or import is already staged. Restart Bonnyread to apply it.")
	case errors.Is(err, backup.ErrSchemaTooNew):
		return problem(422, "schema_too_new", "The archive was created by a newer Bonnyread schema. Upgrade Bonnyread before importing it.")
	case errors.Is(err, backup.ErrSchemaUnknown):
		return problem(422, "schema_unknown", "The archive's schema version is not one this build recognises.")
	case errors.Is(err, backup.ErrLogicalUpgradeDialect), errors.Is(err, backup.ErrDialectMismatch), errors.Is(err, backup.ErrUnsupportedManifest), errors.Is(err, backup.ErrCorruptArchive),
		errors.Is(err, backup.ErrIntegrity), errors.Is(err, backup.ErrUnsafeMember), errors.Is(err, backup.ErrArchiveLimit):
		return problem(422, "validation_failed", "The archive is invalid or incompatible with this build.")
	default:
		return err
	}
}

// QueueBackupImport stages the upload and returns its durable River job ID.
func (app *App) QueueBackupImport(ctx context.Context, source io.Reader, length int64, confirm bool) (int64, error) {
	if err := checkBackupPermission(ctx); err != nil {
		return 0, err
	}
	if app.store.IsPostgres() {
		return 0, backupProblem(store.ErrExternalBackup)
	}
	if length > app.backups.uploadLimit {
		return 0, backupUploadTooLarge()
	}
	// The upload lives alongside the catalog until River consumes it.
	file, err := os.CreateTemp(app.stateDir, ".backup-upload-*")
	if err != nil {
		return 0, err
	}
	queued := false
	defer func() {
		_ = file.Close()
		if !queued {
			_ = os.Remove(file.Name())
		}
	}()
	size, err := io.Copy(file, io.LimitReader(source, app.backups.uploadLimit+1))
	if err != nil {
		return 0, problem(400, "validation_failed", "The archive upload did not complete.")
	}
	if size > app.backups.uploadLimit {
		return 0, backupUploadTooLarge()
	}
	if size == 0 {
		return 0, problem(422, "validation_failed", "Select a logical export archive to import.")
	}
	if err := file.Sync(); err != nil {
		return 0, err
	}
	if err := file.Close(); err != nil {
		return 0, err
	}
	if err := storage.SyncDir(app.stateDir); err != nil {
		return 0, err
	}
	id, err := app.enqueueBackup(ctx, backupArgs{Action: "import", Upload: filepath.Base(file.Name()), ConfirmSanitised: confirm})
	queued = err == nil
	return id, err
}

func backupUploadTooLarge() error {
	return problem(http.StatusRequestEntityTooLarge, "validation_failed", "The archive exceeds the configured import size limit.")
}
