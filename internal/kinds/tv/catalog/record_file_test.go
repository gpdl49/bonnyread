package catalog

import (
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestTVFileLinksSeveralEpisodes(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		// The second slot definition holds the same episode for the same title.
		db.Catalog.SlotDefinition.Create().SetID("tv-uhd").SetName("TV UHD").SetMediaKind(slotdefinition.MediaKindTv).
			SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("UHD").ExecX(ctx)
		profile := db.Catalog.QualityProfile.Create().SetName("TV UHD").SetMediaKind(qualityprofile.MediaKindTv).
			SetItems([]model.QualityProfileItem{}).SetCutoff("fixture").SaveX(ctx)
		placement := db.Catalog.TitleSlot.GetX(ctx, db.first.TitleSlotID)
		uhd := db.Catalog.TitleSlot.Create().SetTitleID(placement.TitleID).SetSlotDefinitionID("tv-uhd").
			SetRootFolderID(tvAcquisitionRoot).SetPath("uhd").SetQualityProfileID(profile.ID).SaveX(ctx)
		other := db.Catalog.ItemSlot.Create().SetItemID(db.second.ItemID).SetTitleSlotID(uhd.ID).SetSlotDefinitionID("tv-uhd").SaveX(ctx)
		// Its slot definition contradicts its TitleSlot.
		inconsistent := db.Catalog.ItemSlot.Create().SetItemID(db.first.ItemID).SetTitleSlotID(placement.ID).SetSlotDefinitionID("tv-uhd").SaveX(ctx)

		record := func(journal store.TVImportJournal, slots ...int64) (file *ent.CatalogFile, err error) {
			err = db.Transact(ctx, func(tx *store.Tx) error {
				file, err = recordTVFile(ctx, tx, journal, store.FileTransfer{}, slots...)
				return err
			})
			return file, err
		}
		for name, tc := range map[string]struct {
			slots []int64
			want  error
		}{
			"no slots":          {nil, ErrTVImportTargetInvalid},
			"unknown slot":      {[]int64{db.first.ID, 1 << 40}, ErrTVImportTargetInvalid},
			"two versions":      {[]int64{db.first.ID, other.ID}, ErrCatalogFileMismatch},
			"inconsistent slot": {[]int64{inconsistent.ID}, ErrCatalogFileMismatch},
		} {
			if _, err := record(tvTestJournal, tc.slots...); !errors.Is(err, tc.want) {
				t.Errorf("%s: %v, want %v", name, err, tc.want)
			}
		}
		if count := db.Catalog.CatalogFile.Query().CountX(ctx); count != 0 {
			t.Fatalf("refusals left %d files", count)
		}

		file, err := record(tvTestJournal, db.second.ID, db.first.ID, db.first.ID)
		if err != nil {
			t.Fatal(err)
		}
		if links := db.Catalog.CatalogFile.GetX(ctx, file.ID).QueryLinks().CountX(ctx); links != 2 {
			t.Errorf("a double episode has %d links, want 2", links)
		}
		if covered := db.Catalog.ItemSlot.Query().Where(itemslot.CoverageEQ(itemslot.CoverageComplete)).CountX(ctx); covered != 2 {
			t.Errorf("a double episode covers %d slots, want 2", covered)
		}
		next := tvTestJournal
		next.LibraryPath = "tvdb-900/Season 1/b.mkv"
		if _, err := record(next, db.first.ID); !errors.Is(err, ErrTVImportSlotCovered) {
			t.Errorf("second file for an episode: %v", err)
		}
		next.LibraryPath = "uhd/Season 1/a.mkv"
		if _, err := record(next, other.ID); err != nil {
			t.Errorf("the same episode in another slot: %v", err)
		}
	})
}
