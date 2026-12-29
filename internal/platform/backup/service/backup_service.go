package service

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type Service struct {
	mu          sync.Mutex
	uploadLimit atomic.Int64
	config      *Config
	store       *store.Store
	stateDir    func() string
	checkWrite  func(context.Context, string) error
}

type Config struct {
	directory   string
	interval    time.Duration
	passphrase  string
	node        string
	uploadLimit int64
	version     string
}

// Prepare validates backup settings before the store applies migrations.
func Prepare(ctx context.Context, stateDir, directory, passphrase, node, version string, interval time.Duration, uploadLimit int64, checkDirectory func(context.Context, string) error) (*Config, error) {
	service := &Config{directory: directory, interval: interval, passphrase: passphrase, node: node, version: version, uploadLimit: uploadLimit}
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
		service.directory = backup.BackupsDir(stateDir)
	}
	directory, err := filepath.Abs(service.directory)
	if err != nil {
		return nil, err
	}
	service.directory = directory
	if err := checkDirectory(ctx, directory); err != nil {
		return nil, err
	}
	return service, nil
}

func New(config *Config, db *store.Store, stateDir func() string, checkWrite func(context.Context, string) error) *Service {
	service := &Service{config: config, store: db, stateDir: stateDir, checkWrite: checkWrite}
	service.uploadLimit.Store(config.uploadLimit)
	return service
}

func (service *Config) StoreOptions() store.BackupOptions {
	return store.BackupOptions{
		Directory: service.directory, AppVersion: service.version, Node: service.node, Passphrase: service.passphrase,
	}
}

func (service *Service) List() ([]backup.Entry, error) {
	return backup.List(service.config.directory)
}

func (service *Service) Open(name string) (*os.File, error) {
	root, err := os.OpenRoot(service.config.directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := checkBackupFile(root, name); err != nil {
		return nil, err
	}
	file, err := root.Open(name)
	return file, err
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

func (service *Service) Delete(name string) error {
	service.mu.Lock()
	defer service.mu.Unlock()
	root, err := os.OpenRoot(service.config.directory)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := checkBackupFile(root, name); err != nil {
		return err
	}
	return root.Remove(name)
}

func (service *Service) Stage(ctx context.Context, name, passphrase string) error {
	if service.store.IsPostgres() {
		return store.ErrExternalBackup
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	root, err := os.OpenRoot(service.config.directory)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := checkBackupFile(root, name); err != nil {
		return err
	}
	if passphrase == "" {
		passphrase = service.config.passphrase
	}
	versions, err := store.SchemaVersions()
	if err != nil {
		return err
	}
	_, err = backup.StageRestoreWhileOpen(ctx, backup.StageOptions{
		StateDir: service.stateDir(), Archive: filepath.Join(service.config.directory, name), Passphrase: passphrase, SchemaVersions: versions,
	})
	return err
}

// QueueImport stages the upload and returns its durable River job ID.
func (service *Service) QueueImport(ctx context.Context, source io.Reader, length int64, confirm bool) (int64, error) {
	if service.store.IsPostgres() {
		return 0, store.ErrExternalBackup
	}
	uploadLimit := service.uploadLimit.Load()
	if length > uploadLimit {
		return 0, ErrUploadTooLarge
	}
	// The upload lives alongside the catalog until River consumes it.
	file, err := os.CreateTemp(service.stateDir(), ".backup-upload-*")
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
	size, err := io.Copy(file, io.LimitReader(source, uploadLimit+1))
	if err != nil {
		return 0, ErrUploadIncomplete
	}
	if size > uploadLimit {
		return 0, ErrUploadTooLarge
	}
	if size == 0 {
		return 0, ErrUploadEmpty
	}
	if err := file.Sync(); err != nil {
		return 0, err
	}
	if err := file.Close(); err != nil {
		return 0, err
	}
	if err := storage.SyncDir(service.stateDir()); err != nil {
		return 0, err
	}
	id, err := service.Enqueue(ctx, Args{Action: "import", Upload: filepath.Base(file.Name()), ConfirmSanitised: confirm})
	queued = err == nil
	return id, err
}

var (
	ErrUploadTooLarge   = errors.New("The archive exceeds the configured import size limit.")
	ErrUploadIncomplete = errors.New("The archive upload did not complete.")
	ErrUploadEmpty      = errors.New("Select a logical export archive to import.")
	ErrJobNotFound      = errors.New("Backup job not found.")
)

func (service *Service) Directory() string { return service.config.directory }

func (service *Service) SetUploadLimit(limit int64) {
	service.uploadLimit.Store(limit)
}
