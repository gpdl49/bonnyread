package roots

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

const RootFolderBootstrapID = 1
const LegacyLibraryRootID = "library"

// Protect configured adoption trees before SQLite or restore can write state.
// A former configured path may be absent after a catalog remap.
func ValidateConfiguredAdoption(ctx context.Context, config BootstrapConfig) error {
	var available []string
	for _, path := range config.AdoptionRoots {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			available = append(available, path)
		}
	}
	_, err := libraryadoption.Open(ctx, available, config.DownloadDir, config.StateDir)
	return err
}

func (service *Service) Setup(ctx context.Context, config BootstrapConfig, movie MovieBootstrap, tv TVBootstrap) error {
	seeded, err := service.store.Catalog.RootFolderBootstrap.Query().Exist(ctx)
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
		if err := service.bootstrapRootFolders(ctx, config); err != nil {
			return fmt.Errorf("bootstrap root folders: %w", err)
		}
	}
	if err := tv.SetupMonitoringRoot(ctx, config.TVLibraryDir); err != nil {
		return fmt.Errorf("configure TV library: %w", err)
	}
	if err := service.store.Transact(ctx, func(tx *store.Tx) error {
		return movie.EnsureRequestSlot(ctx, tx)
	}); err != nil {
		return err
	}
	if err := tv.EnsureRequestSlot(ctx); err != nil {
		return fmt.Errorf("choose the default TV request slot: %w", err)
	}
	rows, err := service.store.Catalog.RootFolder.Query().All(ctx)
	if err != nil {
		return err
	}
	service.setAdoptionRoots(rows)
	for _, row := range rows {
		if row.ID == tv.MonitoringRootID() {
			continue // The tv_root health check logs it, outside the migration lock.
		}
		if reason, _ := InspectRoot(row, service.availableBytes); reason != "" {
			slog.Warn("Library root unavailable", "code", "platform.root_unavailable", "root_id", row.ID, "reason", reason)
		}
	}
	return nil
}

// Atlas creates the tables before startup. Runtime configuration supplies the
// actual paths. The catalog bindings and bootstrap ledger commit together.
func (service *Service) bootstrapRootFolders(ctx context.Context, config BootstrapConfig) error {
	library, err := filepath.EvalSymlinks(config.LibraryDir)
	if err != nil {
		return fmt.Errorf("resolve configured library: %w", err)
	}
	if !placement.CanonicalLibraryPath(library) {
		return errors.New("the configured library must be an absolute directory")
	}
	if _, err := libraryadoption.Open(ctx, config.AdoptionRoots, service.downloadDir, service.stateDir, library); err != nil {
		return err
	}
	if err := service.ValidateRootLocation(ctx, library, nil, ""); err != nil {
		return err
	}
	dir, err := placement.OpenLibrary(library)
	if err != nil {
		return err
	}
	defer dir.Close()
	marker := uuid.New()
	created := false
	err = service.store.Transact(ctx, func(tx *store.Tx) error {
		create := tx.Catalog.RootFolder.Create().SetID(LegacyLibraryRootID).SetPath(library).
			SetMediaKind(rootfolder.MediaKindMovie).SetMarker(marker).SetDefaultImport(true)
		if err := create.Exec(ctx); err != nil {
			return err
		}
		for _, path := range config.AdoptionRoots {
			if err := bootstrapAdoptionRoot(ctx, tx, path); err != nil {
				return err
			}
		}
		if err := tx.Catalog.RootFolderBootstrap.Create().SetID(RootFolderBootstrapID).Exec(ctx); err != nil {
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
