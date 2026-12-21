package app

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/placement"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

const (
	tvMonitoringRootID      = "tv-library"
	tvMonitoringSlotID      = "tv-hd"
	tvMonitoringProfileName = "Bonnyread TV HD"
)

func (app *App) setupTVMonitoringRoot(ctx context.Context, configured string) error {
	if configured == "" {
		return nil
	}
	if !filepath.IsAbs(configured) {
		return invalidRootPath()
	}
	path, err := filepath.EvalSymlinks(configured)
	if err != nil {
		return invalidRootPath()
	}
	dir, err := placement.OpenLibrary(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	marker := uuid.New()
	createdMarker := false
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		root, err := tx.Catalog.RootFolder.Get(ctx, tvMonitoringRootID)
		if err == nil {
			if root.Path != path || root.MediaKind != rootfolder.MediaKindTv || root.ReadOnly {
				return errors.New("the configured TV library does not match the existing catalog root")
			}
			return placement.VerifyMarker(dir, root.Marker)
		}
		if !ent.IsNotFound(err) {
			return err
		}
		roots, err := tx.Catalog.RootFolder.Query().All(ctx)
		if err != nil {
			return err
		}
		if err := app.validateRootLocation(ctx, path, roots, ""); err != nil {
			return err
		}
		if err := tx.Catalog.SlotDefinition.Create().SetID(tvMonitoringSlotID).SetName("HD").
			SetMediaKind(slotdefinition.MediaKindTv).SetQualityFamily(slotdefinition.QualityFamilyVideo).
			SetScoreDomain("tv").SetDiscriminator("HD").SetSeasonFolder(true).Exec(ctx); err != nil {
			return err
		}
		items := []model.QualityProfileItem{
			{Name: "HDTV-1080p", Qualities: []string{"HDTV-1080p"}, Allowed: true},
			{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		}
		if err := tx.Catalog.QualityProfile.Create().SetName(tvMonitoringProfileName).SetMediaKind(qualityprofile.MediaKindTv).
			SetItems(items).SetCutoff("WEBDL-1080p").Exec(ctx); err != nil {
			return err
		}
		if err := tx.Catalog.RootFolder.Create().SetID(tvMonitoringRootID).SetPath(path).SetMediaKind(rootfolder.MediaKindTv).
			SetSlotDefinitionID(tvMonitoringSlotID).SetMarker(marker).SetDefaultImport(true).Exec(ctx); err != nil {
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
