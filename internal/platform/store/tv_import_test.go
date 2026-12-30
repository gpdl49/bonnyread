package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

var tvTestJournal = TVImportJournal{RootFolderID: tvAcquisitionRoot, SourcePath: "bonnyread-tv/x/a.mkv",
	LibraryPath: "tvdb-900/Season 1/a.mkv", SHA256: strings.Repeat("a", 64), SizeBytes: 42}

func TestTVFileLinksSeveralEpisodes(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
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

		record := func(journal TVImportJournal, slots ...int64) (file *ent.CatalogFile, err error) {
			err = db.Transact(ctx, func(tx *Tx) error {
				file, err = tx.recordTVFile(ctx, journal, FileTransfer{}, slots...)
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

func TestCatalogFileConstraints(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		create := func(root, path string) *ent.CatalogFileCreate {
			return db.Catalog.CatalogFile.Create().SetRootFolderID(root).SetPath(path).SetSizeBytes(1).SetTitleSlotID(db.first.TitleSlotID)
		}
		file := create(tvAcquisitionRoot, "a.mkv").SaveX(ctx)
		wantConstraint(t, "same path", create(tvAcquisitionRoot, "a.mkv").Exec(ctx))
		wantConstraint(t, "absolute path", create(tvAcquisitionRoot, "/a.mkv").Exec(ctx))
		wantConstraint(t, "unknown root", create("unknown", "b.mkv").Exec(ctx))
		wantConstraint(t, "unknown title slot", create(tvAcquisitionRoot, "b.mkv").SetTitleSlotID(1<<40).Exec(ctx))
		wantConstraint(t, "missing without a time", file.Update().SetState(catalogfile.StateMissing).Exec(ctx))
		wantConstraint(t, "present with a missing time", file.Update().SetMissingSince(time.Now()).Exec(ctx))
		db.Catalog.RootFolder.Create().SetID("tv-next-root").SetPath("/fixtures/next-tv").
			SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).ExecX(ctx)
		if err := create("tv-next-root", "a.mkv").Exec(ctx); err != nil {
			t.Errorf("same path in another root: %v", err)
		}

		link := func(slot int64) error {
			return db.Catalog.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(slot).Exec(ctx)
		}
		for _, slot := range []int64{db.first.ID, db.second.ID} {
			if err := link(slot); err != nil {
				t.Fatal(err)
			}
		}
		wantConstraint(t, "repeated link", link(db.first.ID))
		wantConstraint(t, "unknown slot", link(1<<40))
		err := db.Catalog.RootFolder.DeleteOneID("tv-next-root").Exec(ctx)
		wantRestricted(t, "delete a root with files", err, db.Catalog.RootFolder.Query().Where(rootfolder.IDEQ("tv-next-root")).ExistX(ctx))

		// Removing the title drops the links and keeps the files, unmapped.
		title := db.Catalog.TitleSlot.GetX(ctx, db.first.TitleSlotID).TitleID
		if err := db.Catalog.Title.DeleteOneID(title).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if kept := db.Catalog.CatalogFile.GetX(ctx, file.ID); kept.TitleSlotID != nil || kept.Path != "a.mkv" ||
			db.Catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(file.ID)).ExistX(ctx) {
			t.Errorf("file after its title was removed: %+v", kept)
		}
	})
}
