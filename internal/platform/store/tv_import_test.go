package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

var tvTestJournal = TVImportJournal{RootFolderID: tvAcquisitionRoot, SourcePath: "bonnyread-tv/x/a.mkv",
	LibraryPath: "tvdb-900/Season 1/a.mkv", SHA256: strings.Repeat("a", 64), SizeBytes: 42}

func (db tvAcquisitionFixture) mustImporting(t *testing.T) *ent.Download {
	t.Helper()
	return db.mustObserve(t, db.mustDownload(t, "chosen"), TVObservation{Phase: download.PhaseImporting, Journal: &tvTestJournal})
}

func (db tvAcquisitionFixture) completeImport(ctx context.Context, id string, version int64) (row *ent.Download, file *ent.CatalogFile, err error) {
	err = db.Transact(ctx, func(tx *Tx) error {
		row, file, err = tx.CompleteTVImport(ctx, id, version, FileTransfer{})
		return err
	})
	return row, file, err
}

// wantNothingRecorded checks that a refusal left no trace.
func (db tvAcquisitionFixture) wantNothingRecorded(t *testing.T, name string, before *ent.Download) {
	t.Helper()
	ctx := t.Context()
	files, links := db.Catalog.CatalogFile.Query().CountX(ctx), db.Catalog.CatalogFileLink.Query().CountX(ctx)
	if after := db.Catalog.Download.GetX(ctx, before.ID); files != 0 || links != 0 || after.String() != before.String() {
		t.Errorf("%s: %d files, %d links and download\n%s\nwant\n%s", name, files, links, after, before)
	}
}

func TestCompleteTVImport(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		root := t.TempDir()
		sentinel := filepath.Join(root, "sentinel")
		if err := os.WriteFile(sentinel, []byte("unchanged"), 0600); err != nil {
			t.Fatal(err)
		}
		db.Catalog.RootFolder.UpdateOneID(tvAcquisitionRoot).SetPath(root).ExecX(ctx)
		row := db.mustImporting(t)
		slot := db.Catalog.ItemSlot.GetX(ctx, db.first.ID)

		// The journal stays authoritative after a move and an unmonitor.
		db.Catalog.RootFolder.Create().SetID("tv-next-root").SetPath("/fixtures/next-tv").
			SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).ExecX(ctx)
		db.Catalog.TitleSlot.UpdateOneID(slot.TitleSlotID).SetRootFolderID("tv-next-root").SetPath("moved").ExecX(ctx)
		slot = slot.Update().SetMonitored(false).SaveX(ctx)

		done, file, err := db.completeImport(ctx, row.ID, row.Version)
		if err != nil {
			t.Fatal(err)
		}
		if done.Phase != download.PhaseImported || !downloadrow.DownloadTerminal(done.Phase) || done.Version != row.Version+1 || done.LibraryPath != tvTestJournal.LibraryPath {
			t.Errorf("completed download: %+v", done)
		}
		file = db.Catalog.CatalogFile.GetX(ctx, file.ID)
		if file.RootFolderID != tvAcquisitionRoot || file.Path != tvTestJournal.LibraryPath || file.TitleSlotID == nil || *file.TitleSlotID != slot.TitleSlotID ||
			file.SizeBytes != 42 || file.Sha256 == nil || *file.Sha256 != tvTestJournal.SHA256 || file.State != catalogfile.StatePresent || file.MissingSince != nil {
			t.Errorf("recorded file: %+v", file)
		}
		if link := db.Catalog.CatalogFileLink.Query().OnlyX(ctx); link.FileID != file.ID || link.ItemSlotID != slot.ID {
			t.Errorf("recorded link: %+v", link)
		}
		if after := db.Catalog.ItemSlot.GetX(ctx, slot.ID); after.Coverage != itemslot.CoverageComplete || after.Version != slot.Version+1 || after.Monitored {
			t.Errorf("covered slot: %+v", after)
		}
		if other := db.Catalog.ItemSlot.GetX(ctx, db.second.ID); other.Coverage != itemslot.CoverageNone || other.Version != db.second.Version {
			t.Errorf("another episode changed: %+v", other)
		}

		if _, _, err := db.completeImport(ctx, row.ID, row.Version); !errors.Is(err, ErrTVDownloadStale) {
			t.Errorf("repeat with the old version: %v", err)
		}
		if _, _, err := db.completeImport(ctx, row.ID, done.Version); !errors.Is(err, ErrTVTransitionForbidden) {
			t.Errorf("repeat with the new version: %v", err)
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		if body, err := os.ReadFile(sentinel); err != nil || string(body) != "unchanged" || len(entries) != 1 {
			t.Errorf("the library root changed: %v, %q, %v", entries, body, err)
		}
	})
}

func TestCompleteTVImportRefusals(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		if _, _, err := db.completeImport(ctx, "unknown", 1); !ent.IsNotFound(err) {
			t.Errorf("unknown download: %v", err)
		}
		row := db.mustDownload(t, "chosen")
		if _, _, err := db.completeImport(ctx, row.ID, row.Version); !errors.Is(err, ErrTVTransitionForbidden) {
			t.Errorf("import without a journal: %v", err)
		}
		row = db.mustObserve(t, row, TVObservation{Phase: download.PhaseImporting, Journal: &tvTestJournal})
		row = db.mustObserve(t, row, TVObservation{Phase: download.PhaseImportBlocked})
		if _, _, err := db.completeImport(ctx, row.ID, row.Version); !errors.Is(err, ErrTVTransitionForbidden) {
			t.Errorf("blocked import: %v", err)
		}
		row = db.mustObserve(t, row, TVObservation{Phase: download.PhaseImporting})
		refuse := func(name string, want error) {
			t.Helper()
			before := db.Catalog.ItemSlot.GetX(ctx, db.first.ID)
			// Commit after the refusal: it must not have written anything.
			var got error
			if err := db.Transact(ctx, func(tx *Tx) error {
				_, _, got = tx.CompleteTVImport(ctx, row.ID, row.Version, FileTransfer{})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(got, want) {
				t.Errorf("%s: %v, want %v", name, got, want)
			}
			db.wantNothingRecorded(t, name, row)
			if after := db.Catalog.ItemSlot.GetX(ctx, db.first.ID); after.String() != before.String() {
				t.Errorf("%s changed the slot: %s", name, after)
			}
		}

		// A sanitized backup blanks the URL and keeps the journal.
		setURL := func(url string) {
			t.Helper()
			if _, err := db.State.DB.ExecContext(ctx, Bind(db.IsPostgres(), "UPDATE downloads SET nzb_url = ? WHERE id = ?"), url, row.ID); err != nil {
				t.Fatal(err)
			}
			row = db.Catalog.Download.GetX(ctx, row.ID)
		}
		url := row.NzbURL
		setURL("")
		refuse("restored download", ErrTVDownloadRestored)
		setURL(url)

		db.Catalog.ItemSlot.UpdateOneID(db.first.ID).SetCoverage(itemslot.CoverageComplete).ExecX(ctx)
		refuse("covered slot", ErrTVImportSlotCovered)
		db.Catalog.ItemSlot.UpdateOneID(db.first.ID).SetCoverage(itemslot.CoverageNone).ExecX(ctx)
		db.Catalog.Item.UpdateOneID(db.first.ItemID).SetCatalogState(item.CatalogStateTombstoned).ExecX(ctx)
		refuse("removed episode", ErrTVImportTargetInvalid)
		db.Catalog.Item.UpdateOneID(db.first.ItemID).SetCatalogState(item.CatalogStateComplete).ExecX(ctx)

		// A failure later in the caller's Tx undoes the whole completion.
		rollback := errors.New("reject transaction")
		if err := db.Transact(ctx, func(tx *Tx) error {
			_, _, err := tx.CompleteTVImport(ctx, row.ID, row.Version, FileTransfer{})
			return errors.Join(err, rollback)
		}); !errors.Is(err, rollback) {
			t.Fatal(err)
		}
		db.wantNothingRecorded(t, "rollback", row)
		if slot := db.Catalog.ItemSlot.GetX(ctx, db.first.ID); slot.Coverage != itemslot.CoverageNone {
			t.Errorf("rollback left coverage %s", slot.Coverage)
		}

		// An unmapped file already recorded at the destination blocks the
		// import, and the caller can record that in the same Tx.
		db.Catalog.CatalogFile.Create().SetRootFolderID(tvAcquisitionRoot).SetPath(tvTestJournal.LibraryPath).SetSizeBytes(1).ExecX(ctx)
		if err := db.Transact(ctx, func(tx *Tx) error {
			if _, _, err := tx.CompleteTVImport(ctx, row.ID, row.Version, FileTransfer{}); !errors.Is(err, ErrTVImportPathTaken) {
				t.Errorf("taken path: %v", err)
			}
			_, _, err := tx.RecordTVObservation(ctx, row.ID, row.Version, TVObservation{Phase: download.PhaseImportBlocked, Detail: "library_path_conflict"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if after := db.Catalog.Download.GetX(ctx, row.ID); after.Phase != download.PhaseImportBlocked || db.Catalog.CatalogFileLink.Query().CountX(ctx) != 0 {
			t.Errorf("after a path conflict: %+v", after)
		}
	})
}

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
