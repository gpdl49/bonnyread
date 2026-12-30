package tv

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const (
	MonitoringRootID      = libraryroots.TVMonitoringRootID
	MonitoringSlotID      = "tv-hd"
	MonitoringProfileName = "Bonnyread TV HD"
)

var ErrLibraryMismatch = errors.New("the configured TV library does not match the existing catalog root")

// SetupMonitoringRoot registers the TV root on first setup and refuses any
// directory that it cannot use. A registered root may be unavailable: setup
// checks only its catalog row, because this runs under the PostgreSQL migration
// lock and a network mount can hang. The tv_root health check reports the
// root's state, and every write verifies the marker again.
func SetupMonitoringRoot(ctx context.Context, db *store.Store, configured string, validate func(context.Context, string, []*ent.RootFolder, string) error) error {
	if configured == "" {
		return nil
	}
	if !filepath.IsAbs(configured) {
		return libraryroots.InvalidRootPath()
	}
	root, err := db.Catalog.RootFolder.Get(ctx, MonitoringRootID)
	if err == nil {
		// CheckLibraryPath compares the path after the lock is released.
		if root.MediaKind != rootfolder.MediaKindTv || root.ReadOnly {
			return ErrLibraryMismatch
		}
		return nil
	}
	if !ent.IsNotFound(err) {
		return err
	}
	path, err := filepath.EvalSymlinks(configured)
	if err != nil {
		return libraryroots.InvalidRootPath()
	}
	dir, err := placement.OpenLibrary(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	marker := uuid.New()
	createdMarker := false
	err = db.Transact(ctx, func(tx *store.Tx) error {
		roots, err := tx.Catalog.RootFolder.Query().All(ctx)
		if err != nil {
			return err
		}
		if err := validate(ctx, path, roots, ""); err != nil {
			return err
		}
		if err := tx.Catalog.SlotDefinition.Create().SetID(MonitoringSlotID).SetName("HD").
			SetMediaKind(slotdefinition.MediaKindTv).SetQualityFamily(slotdefinition.QualityFamilyVideo).
			SetScoreDomain("tv").SetDiscriminator("HD").SetSeasonFolder(true).Exec(ctx); err != nil {
			return err
		}
		items := []model.QualityProfileItem{
			{Name: "HDTV-1080p", Qualities: []string{"HDTV-1080p"}, Allowed: true},
			{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		}
		if err := tx.Catalog.QualityProfile.Create().SetName(MonitoringProfileName).SetMediaKind(qualityprofile.MediaKindTv).
			SetItems(items).SetCutoff("WEBDL-1080p").Exec(ctx); err != nil {
			return err
		}
		if err := tx.Catalog.RootFolder.Create().SetID(MonitoringRootID).SetPath(path).SetMediaKind(rootfolder.MediaKindTv).
			SetSlotDefinitionID(MonitoringSlotID).SetMarker(marker).SetDefaultImport(true).Exec(ctx); err != nil {
			return err
		}
		if err := placement.CreateMarker(dir, marker); err != nil {
			return err
		}
		createdMarker = true
		return nil
	})
	if err != nil && createdMarker && placement.VerifyMarker(dir, marker) == nil {
		return errors.Join(err, dir.Remove(placement.RootMarker))
	}
	return err
}

// CheckLibraryPath refuses a configured path that is not the registered TV
// root. The stored canonical path needs no filesystem access, so its mount may
// be gone. Any other spelling must resolve to that path now, because an
// unresolved alias proves nothing.
func CheckLibraryPath(ctx context.Context, db *store.Store, configured string) error {
	if configured == "" {
		return nil
	}
	root, err := db.Catalog.RootFolder.Get(ctx, MonitoringRootID)
	if err != nil {
		return err
	}
	if strings.TrimRight(configured, "/") == root.Path {
		return nil
	}
	if path, err := filepath.EvalSymlinks(configured); err != nil || path != root.Path {
		return ErrLibraryMismatch
	}
	return nil
}

// EnsureRequestSlot marks the built-in TV slot as the default for requests
// if no TV slot is (DOM-041). It runs at every start, so it also covers slots
// created before the flag was set and restored backups. An existing default
// and every other slot stay as they are.
func EnsureRequestSlot(ctx context.Context, db *store.Store) error {
	return db.Transact(ctx, func(tx *store.Tx) error {
		tv := slotdefinition.MediaKindEQ(slotdefinition.MediaKindTv)
		exists, err := tx.Catalog.SlotDefinition.Query().Where(tv, slotdefinition.DefaultForRequests(true)).Exist(ctx)
		if err != nil || exists {
			return err
		}
		return tx.Catalog.SlotDefinition.Update().Where(slotdefinition.IDEQ(MonitoringSlotID), tv).SetDefaultForRequests(true).Exec(ctx)
	})
}

type MonitoringRoot struct {
	db       *store.Store
	validate func(context.Context, string, []*ent.RootFolder, string) error
	problem  func(error) error
}

func NewMonitoringRoot(db *store.Store, validate func(context.Context, string, []*ent.RootFolder, string) error, problem func(error) error) *MonitoringRoot {
	return &MonitoringRoot{db: db, validate: validate, problem: problem}
}

func (root *MonitoringRoot) SetupMonitoringRoot(ctx context.Context, path string) error {
	return root.problem(SetupMonitoringRoot(ctx, root.db, path, root.validate))
}

func (root *MonitoringRoot) EnsureRequestSlot(ctx context.Context) error {
	return EnsureRequestSlot(ctx, root.db)
}

func (*MonitoringRoot) MonitoringRootID() string { return MonitoringRootID }
