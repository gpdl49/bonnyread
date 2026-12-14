// Package app implements the first-live movie workflow and HTTP backend.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/health"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/libraryadoption"
	"github.com/gpdl49/bonnyread/internal/nzbfast"
	"github.com/gpdl49/bonnyread/internal/placement"
	"github.com/gpdl49/bonnyread/internal/settingspreview"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/event"
)

const (
	Slot                = "1080p"
	IndexerID           = "fixture-newznab"
	BuildVersion        = "0.2.0"
	MinClientAPIVersion = "0.1.0"
)

type Config struct {
	StateDir          string
	DownloadDir       string
	LibraryDir        string
	AdoptionRoots     []string
	IndexerOrigin     string
	IndexerKey        string
	NZBFastOrigin     string
	NZBFastKey        string
	OwnerName         string
	OwnerPasswordFile string
	RadarrPreview     SettingsPreviewSource
	SonarrPreview     SettingsPreviewSource
}

type App struct {
	store            *store.Store
	acquisition      *acquisition.Client
	adoption         *libraryadoption.Library
	downloader       downloader
	files            mediaRoots
	downloadDir      string
	libraryDir       string
	server           *ent.Server
	settingsPreview  map[gen.SettingsSource]*settingspreview.Client
	health           *health.Service
	ownerPermissions map[string]bool
}

type downloader interface {
	Verify(context.Context, string) error
	Add(context.Context, string, []byte) (nzbfast.AddReceipt, error)
	Observe(context.Context, string, string) (nzbfast.Observation, error)
}

type mediaRoots interface {
	Close() error
	DownloadDir(storage, category, marker string) (string, error)
	DownloadFile(string) (string, error)
	Inspect(context.Context, string) (placement.Fingerprint, error)
	Commit(context.Context, placement.Effect) error
	LibraryFiles(func(string) bool) (map[string]int64, error)
}

func Open(ctx context.Context, config Config) (*App, error) {
	adoption, err := libraryadoption.Open(ctx, config.AdoptionRoots, config.DownloadDir, config.LibraryDir, config.StateDir)
	if err != nil {
		return nil, err
	}
	// PLT-112: swap a staged restore in before the database is opened; the
	// restored database then migrates (with DEP-093 protection) as usual.
	restored, err := backup.ApplyPendingRestore(ctx, config.StateDir, time.Now())
	if err != nil {
		return nil, fmt.Errorf("apply staged restore: %w", err)
	}
	if restored != nil {
		slog.Info("Applied staged restore", "schema", restored.Manifest.SchemaVersion,
			"created_at", restored.Manifest.CreatedAt, "pre_restore", restored.PreRestore)
	}
	db, err := store.Open(ctx, config.StateDir)
	if err != nil {
		return nil, err
	}
	app := &App{store: db, adoption: adoption}
	if err := app.setup(ctx, config); err != nil {
		_ = app.Close()
		return nil, err
	}
	return app, nil
}

func (app *App) setup(ctx context.Context, config Config) error {
	if err := app.setupSettingsPreview(config); err != nil {
		return err
	}
	var err error
	app.files, err = placement.Open(config.DownloadDir, config.LibraryDir)
	if err != nil {
		return err
	}
	app.downloadDir, err = filepath.EvalSymlinks(config.DownloadDir)
	if err != nil {
		return err
	}
	app.libraryDir, err = filepath.EvalSymlinks(config.LibraryDir)
	if err != nil {
		return err
	}
	app.acquisition, err = acquisition.New(config.IndexerOrigin, config.IndexerKey)
	if err != nil {
		return err
	}
	app.downloader, err = nzbfast.New(config.NZBFastOrigin, config.NZBFastKey)
	if err != nil {
		return err
	}
	if err := app.setupOwner(ctx, config.OwnerName, config.OwnerPasswordFile); err != nil {
		return err
	}
	app.ownerPermissions = ownerPermissionSet()
	if err := app.setupHealth(ctx, config); err != nil {
		return err
	}
	workers := river.NewWorkers()
	river.AddWorker(workers, &worker{app: app})
	health.RegisterWorkers(workers, app.health.Runner, app.store.Catalog)
	return app.store.ConfigureQueue(workers, app.healthPeriodic())
}

func ownerPermissionSet() map[string]bool {
	permissions := []string{
		"authenticated", "metrics:read", "system:read:health", "library:read", "library:create",
		"library:execute:search", "library:execute:grab", "library:execute:import",
		"system:read:jobs", "activity:read", "settings:read",
		"media_management:read", "media_management:create", "media_management:update", "media_management:delete",
	}
	set := make(map[string]bool, len(permissions))
	for _, permission := range permissions {
		set[permission] = true
	}
	return set
}

func (app *App) Start(ctx context.Context) error { return app.store.Queue.Start(ctx) }
func (app *App) Stop(ctx context.Context) error  { return app.store.Queue.StopAndCancel(ctx) }
func (app *App) Close() error {
	var err error
	if app.files != nil {
		err = app.files.Close()
	}
	return errors.Join(err, app.store.Close())
}

func (app *App) Ready(ctx context.Context) error {
	return app.store.State.DB.PingContext(ctx)
}

func (app *App) Backup(ctx context.Context, path string) error {
	if err := app.adoption.CheckWrite(ctx, path); err != nil {
		return err
	}
	return app.store.State.Backup(ctx, path)
}

func (app *App) EventsAfter(ctx context.Context, after int64, limit int) ([]httpapi.Event, error) {
	values, err := app.store.Catalog.Event.Query().Where(event.IDGT(int(after))).Order(ent.Asc("id")).Limit(limit).All(ctx)
	if err != nil {
		return nil, err
	}
	events := make([]httpapi.Event, 0, len(values))
	for _, value := range values {
		events = append(events, httpapi.Event{ID: int64(value.ID), Type: value.Type, Topic: value.Topic, Data: value.Data})
	}
	return events, nil
}

func (app *App) EventBounds(ctx context.Context) (int64, int64, error) {
	var oldest, newest int64
	err := app.store.State.DB.QueryRowContext(ctx, "SELECT coalesce(MIN(id),0), coalesce(MAX(id),0) FROM events").Scan(&oldest, &newest)
	return oldest, newest, err
}

func problem(status int, code, detail string) error {
	return &httpapi.Problem{Status: status, Code: code, Detail: detail}
}

func callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 20*time.Second)
}
