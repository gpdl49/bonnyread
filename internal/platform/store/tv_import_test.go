package store

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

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
