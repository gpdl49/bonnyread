package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/libraryadoption"
	"github.com/gpdl49/bonnyread/internal/placement"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent/rootfolder"
)

const rootFolderBootstrapID = 1
const legacyLibraryRootID = "library"

// Protect configured adoption trees before SQLite or restore can write state.
// A former configured path may be absent after a catalog remap.
func validateConfiguredAdoption(ctx context.Context, config Config) error {
	var available []string
	for _, path := range config.AdoptionRoots {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			available = append(available, path)
		}
	}
	_, err := libraryadoption.Open(ctx, available, config.DownloadDir, config.StateDir)
	return err
}

func (app *App) setupRootFolders(ctx context.Context, config Config) error {
	seeded, err := app.store.Catalog.RootFolderBootstrap.Query().Exist(ctx)
	if err != nil {
		return err
	}
	switch {
	case !seeded && config.LibraryDir == "" && len(config.AdoptionRoots) > 0:
		return errors.New("library adoption roots need BONNYREAD_LIBRARY_DIR")
	case !seeded && config.LibraryDir == "":
		// A fresh install adds its library in first run (F1); the ledger
		// stays unwritten so a later configured path still bootstraps.
	case !seeded:
		if err := app.bootstrapRootFolders(ctx, config); err != nil {
			return fmt.Errorf("bootstrap root folders: %w", err)
		}
	}
	if err := app.setupTVMonitoringRoot(ctx, config.TVLibraryDir); err != nil {
		return fmt.Errorf("configure TV library: %w", err)
	}
	if err := app.ensureTVRequestSlot(ctx); err != nil {
		return fmt.Errorf("choose the default TV request slot: %w", err)
	}
	// D20, RDM-005: keep the unified movie catalog in step with the legacy
	// movie rows, including rows an N-1 binary wrote during a rolling upgrade.
	if err := app.store.ProjectMovies(ctx); err != nil {
		return fmt.Errorf("project movies onto the catalog: %w", err)
	}
	rows, err := app.store.Catalog.RootFolder.Query().All(ctx)
	if err != nil {
		return err
	}
	app.setAdoptionRoots(rows)
	for _, row := range rows {
		if row.ID == tvMonitoringRootID {
			continue // The tv_root health check logs it, outside the migration lock.
		}
		if reason, _ := inspectRoot(row); reason != "" {
			slog.Warn("Library root unavailable", "code", "platform.root_unavailable", "root_id", row.ID, "reason", reason)
		}
	}
	return nil
}

// Atlas creates the tables before startup. Runtime configuration supplies the
// actual paths. The catalog bindings and bootstrap ledger commit together.
func (app *App) bootstrapRootFolders(ctx context.Context, config Config) error {
	library, err := filepath.EvalSymlinks(config.LibraryDir)
	if err != nil {
		return fmt.Errorf("resolve configured library: %w", err)
	}
	if !placement.CanonicalLibraryPath(library) {
		return errors.New("the configured library must be an absolute directory")
	}
	if _, err := libraryadoption.Open(ctx, config.AdoptionRoots, app.downloadDir, app.stateDir, library); err != nil {
		return err
	}
	if err := app.validateRootLocation(ctx, library, nil, ""); err != nil {
		return err
	}
	dir, err := placement.OpenLibrary(library)
	if err != nil {
		return err
	}
	defer dir.Close()
	marker := uuid.New()
	created := false
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		create := tx.Catalog.RootFolder.Create().SetID(legacyLibraryRootID).SetPath(library).
			SetMediaKind(rootfolder.MediaKindMovie).SetMarker(marker).SetDefaultImport(true)
		if err := create.Exec(ctx); err != nil {
			return err
		}
		for _, path := range config.AdoptionRoots {
			if err := bootstrapAdoptionRoot(ctx, tx, path); err != nil {
				return err
			}
		}
		if _, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), "UPDATE media_files SET root_id = ? WHERE root_id = ''"), legacyLibraryRootID); err != nil {
			return err
		}
		if err := tx.Catalog.RootFolderBootstrap.Create().SetID(rootFolderBootstrapID).Exec(ctx); err != nil {
			return err
		}
		// An existing marker is reported as a mismatch. Never assume that an
		// existing marker belongs to this database during its first upgrade.
		if err := placement.CreateMarker(dir, marker); errors.Is(err, fs.ErrExist) {
			return nil
		} else if err != nil {
			return err
		}
		created = true
		return nil
	})
	if err != nil && created && placement.VerifyMarker(dir, marker) == nil {
		return errors.Join(err, dir.Remove(placement.RootMarker))
	}
	return err
}

func bootstrapAdoptionRoot(ctx context.Context, tx *store.Tx, path string) error {
	dir, err := placement.OpenLibrary(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	marker, err := placement.ReadMarker(dir)
	unmarked := errors.Is(err, placement.ErrRootMarkerMissing)
	if err != nil {
		marker = uuid.New()
	}
	return tx.Catalog.RootFolder.Create().SetID(libraryadoption.LegacyRootID(path)).SetPath(path).
		SetMediaKind(rootfolder.MediaKindMovie).SetMarker(marker).SetReadOnly(true).
		SetLegacyUnmarked(unmarked).Exec(ctx)
}
