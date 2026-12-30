package app

import (
	"testing"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/google/uuid"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

// tvDownloadSlotID returns the one ItemSlot a TV download targets.
func tvDownloadSlotID(t testing.TB, catalog *ent.Client, id string) int64 {
	t.Helper()
	slot, err := downloadrow.DownloadItemSlot(t.Context(), catalog, id)
	if err != nil {
		t.Fatal(err)
	}
	return slot
}

// downloads.root_folder_id is not a foreign key, so root removal itself
// refuses a root that an import journal pins.
func TestRootReferencedByJournaledDownload(t *testing.T) {
	f := newTVImportFixture(t, store.DatabaseConfig{})
	ctx := f.Context()
	catalog := f.app.store.Catalog
	other := catalog.RootFolder.Create().SetID("tv-other-root").SetPath(t.TempDir()).SetMarker(uuid.New()).
		SetMediaKind(rootfolder.MediaKindTv).SaveX(ctx)
	referenced := func() bool {
		t.Helper()
		var inUse bool
		if err := f.app.store.Transact(ctx, func(tx *store.Tx) error {
			var err error
			inUse, err = libraryroots.RootReferenced(ctx, tx, other)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return inUse
	}
	if referenced() {
		t.Fatal("an unused root is referenced")
	}
	row, _ := f.download("Show.S01E01.1080p.WEB-DL")
	catalog.Download.UpdateOneID(row.ID).SetRootFolderID(other.ID).ExecX(ctx)
	if !referenced() {
		t.Fatal("a journaled root is not referenced")
	}
}
