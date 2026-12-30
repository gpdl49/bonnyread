package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"

	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func openTVAcquisitionQueue(t *testing.T, config store.DatabaseConfig, worker *conformanceWorker) tvAcquisitionFixture {
	t.Helper()
	db := openTVAcquisition(t, config)
	workers := river.NewWorkers()
	river.AddWorker(workers, worker)
	if err := db.ConfigureQueue(workers); err != nil {
		t.Fatal(err)
	}
	return db
}

func (db tvAcquisitionFixture) jobs(t *testing.T) []string {
	t.Helper()
	list, err := db.Queue.JobList(t.Context(), river.NewJobListParams())
	if err != nil {
		t.Fatal(err)
	}
	var args []string
	for _, job := range list.Jobs {
		args = append(args, string(job.EncodedArgs))
	}
	return args
}

func tvTestRelease(key string) model.Release {
	return model.Release{Protocol: model.ProtocolUsenet, ID: "managed:" + tvAcquisitionIndexer + ":" + key,
		Title: "The.Paper.Lighthouse.S01E01.1080p.WEB-DL", NZBURL: "http://127.0.0.1/api?t=get&id=" + key, SizeBytes: 1234, Accepted: true}
}

func (db tvAcquisitionFixture) claimGrab(ctx context.Context, slot int64, release model.Release) (row *ent.Download, created bool, err error) {
	err = db.Transact(ctx, func(tx *store.Tx) error {
		row, created, err = ClaimTVGrab(ctx, tx, slot, release)
		return err
	})
	return row, created, err
}

func (db tvAcquisitionFixture) claimIntent(ctx context.Context, id string, version int64) (row *ent.Download, err error) {
	err = db.Transact(ctx, func(tx *store.Tx) error {
		row, err = ClaimTVAddIntent(ctx, tx, id, version)
		return err
	})
	return row, err
}

func (db tvAcquisitionFixture) observe(ctx context.Context, id string, version int64, next store.TVObservation) (row *ent.Download, changed bool, err error) {
	err = db.Transact(ctx, func(tx *store.Tx) error {
		row, changed, err = RecordTVObservation(ctx, tx, id, version, next)
		return err
	})
	return row, changed, err
}

// mustObserve records a change and returns the new row.
func (db tvAcquisitionFixture) mustObserve(t *testing.T, row *ent.Download, next store.TVObservation) *ent.Download {
	t.Helper()
	updated, changed, err := db.observe(t.Context(), row.ID, row.Version, next)
	if err != nil || !changed || updated.Version != row.Version+1 || updated.Phase != next.Phase {
		t.Fatalf("observe %s: %+v, changed %t, %v", next.Phase, updated, changed, err)
	}
	return updated
}

func (db tvAcquisitionFixture) mustDownload(t *testing.T, key string) *ent.Download {
	t.Helper()
	row, created, err := db.claimGrab(t.Context(), db.first.ID, tvTestRelease(key))
	if err != nil || !created {
		t.Fatalf("grab %s: created %t, %v", key, created, err)
	}
	row, err = db.claimIntent(t.Context(), row.ID, row.Version)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestQueueTVSearch(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		db, ctx := openTVAcquisitionQueue(t, config, &conformanceWorker{}), t.Context()
		queue := func(fail error) (id string, err error) {
			err = db.Transact(ctx, func(tx *store.Tx) error {
				row, err := QueueTVSearch(ctx, tx, db.first.ID)
				if err != nil {
					return err
				}
				id = row.ID
				if _, err := db.Queue.InsertTx(ctx, tx.SQL, conformanceJob{Target: id}, nil); err != nil {
					return err
				}
				return fail
			})
			return id, err
		}
		rollback := errors.New("reject transaction")
		if _, err := queue(rollback); !errors.Is(err, rollback) {
			t.Fatal(err)
		}
		if rows, jobs := db.Catalog.TVSearch.Query().CountX(ctx), db.jobs(t); rows != 0 || len(jobs) != 0 {
			t.Fatalf("a rolled-back search left %d rows and jobs %v", rows, jobs)
		}
		id, err := queue(nil)
		if err != nil {
			t.Fatal(err)
		}
		row := db.Catalog.TVSearch.GetX(ctx, id)
		if jobs := db.jobs(t); row.State != tvsearch.StateQueued || row.ItemSlotID != db.first.ID || len(jobs) != 1 || !strings.Contains(jobs[0], id) {
			t.Fatalf("queued search %+v with jobs %v", row, jobs)
		}

		finish := func(id string, state tvsearch.State) error {
			return db.Transact(ctx, func(tx *store.Tx) error { return FinishTVSearch(ctx, tx, id, state) })
		}
		if err := finish(id, tvsearch.StateQueued); err == nil {
			t.Error("a search finished as queued")
		}
		for range 2 {
			if err := finish(id, tvsearch.StateSucceeded); err != nil {
				t.Fatal(err)
			}
		}
		if err := finish(id, tvsearch.StateFailed); !errors.Is(err, store.ErrTVSearchFinished) {
			t.Errorf("changed result: %v", err)
		}
		if err := finish("unknown", tvsearch.StateFailed); !ent.IsNotFound(err) {
			t.Errorf("unknown search: %v", err)
		}
	})
}

func TestTVAcquisitionEligibility(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		slot, placement := db.Catalog.ItemSlot.GetX(ctx, db.first.ID), db.Catalog.TitleSlot.GetX(ctx, db.first.TitleSlotID)
		check := func(name string, want error) {
			t.Helper()
			err := db.Transact(ctx, func(tx *store.Tx) error {
				_, err := QueueTVSearch(ctx, tx, slot.ID)
				return err
			})
			if !errors.Is(err, want) {
				t.Errorf("search, %s: %v, want %v", name, err, want)
			}
			if _, _, err := db.claimGrab(ctx, slot.ID, tvTestRelease("ineligible")); !errors.Is(err, want) {
				t.Errorf("grab, %s: %v, want %v", name, err, want)
			}
		}
		for _, tc := range []struct {
			name      string
			set, undo func() error
			want      error
		}{
			{"unmonitored episode",
				func() error { return slot.Update().SetMonitored(false).Exec(ctx) },
				func() error { return slot.Update().SetMonitored(true).Exec(ctx) }, store.ErrTVSlotNotEligible},
			{"unmonitored series",
				func() error { return placement.Update().SetMonitored(false).Exec(ctx) },
				func() error { return placement.Update().SetMonitored(true).Exec(ctx) }, store.ErrTVSlotNotEligible},
			{"complete coverage",
				func() error { return slot.Update().SetCoverage(itemslot.CoverageComplete).Exec(ctx) },
				func() error { return slot.Update().SetCoverage(itemslot.CoverageNone).Exec(ctx) }, store.ErrTVSlotNotEligible},
			{"removed episode",
				func() error {
					return db.Catalog.Item.UpdateOneID(slot.ItemID).SetCatalogState(item.CatalogStateTombstoned).Exec(ctx)
				},
				func() error {
					return db.Catalog.Item.UpdateOneID(slot.ItemID).SetCatalogState(item.CatalogStateComplete).Exec(ctx)
				}, store.ErrTVSlotNotEligible},
			{"unknown quality profile",
				func() error {
					return placement.Update().SetQualityProfileID(placement.QualityProfileID + 100).Exec(ctx)
				},
				func() error { return placement.Update().SetQualityProfileID(placement.QualityProfileID).Exec(ctx) }, store.ErrTVMonitoringProfileUnavailable},
		} {
			if err := tc.set(); err != nil {
				t.Fatal(err)
			}
			check(tc.name, tc.want)
			if err := tc.undo(); err != nil {
				t.Fatal(err)
			}
		}
		if searches, downloads := db.Catalog.TVSearch.Query().CountX(ctx), db.Catalog.Download.Query().CountX(ctx); searches != 0 || downloads != 0 {
			t.Fatalf("ineligible slots left %d searches and %d downloads", searches, downloads)
		}
		err := db.Transact(ctx, func(tx *store.Tx) error {
			_, err := QueueTVSearch(ctx, tx, 1<<40)
			return err
		})
		if !ent.IsNotFound(err) {
			t.Errorf("unknown slot: %v", err)
		}

		special, err := db.TVEpisodeByTVDBID(ctx, 920)
		if err != nil {
			t.Fatal(err)
		}
		slot = db.Catalog.ItemSlot.Create().SetItemID(special.ID).SetTitleSlotID(placement.ID).
			SetSlotDefinitionID(placement.SlotDefinitionID).SetMonitored(true).SaveX(ctx)
		check("special in a series without specials", store.ErrTVSlotNotEligible)
		db.Catalog.Title.UpdateOneID(placement.TitleID).SetIncludeSpecials(true).ExecX(ctx)
		check("included special", nil)
	})
}

func TestClaimTVGrab(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		for name, mutate := range map[string]func(*model.Release){
			"fixture release": func(r *model.Release) { r.ID = "fixture-guid" },
			"no indexer":      func(r *model.Release) { r.ID = "managed::key" },
			"no key":          func(r *model.Release) { r.ID = "managed:" + tvAcquisitionIndexer },
			"torrent":         func(r *model.Release) { r.Protocol = model.ProtocolTorrent },
			"no NZB":          func(r *model.Release) { r.NZBURL = "" },
		} {
			release := tvTestRelease("invalid")
			mutate(&release)
			if _, _, err := db.claimGrab(ctx, db.first.ID, release); !errors.Is(err, store.ErrTVReleaseInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}

		// Concurrent repeats of one selection create one download.
		const writers = 6
		rows, created, errs := make([]*ent.Download, writers), make([]bool, writers), make([]error, writers)
		var group sync.WaitGroup
		for i := range writers {
			group.Go(func() { rows[i], created[i], errs[i] = db.claimGrab(ctx, db.first.ID, tvTestRelease("chosen")) })
		}
		group.Wait()
		wins := 0
		for i := range writers {
			if errs[i] != nil {
				t.Fatal(errs[i])
			}
			if created[i] {
				wins++
			}
			if rows[i].ID != rows[0].ID {
				t.Errorf("repeated selection returned download %s and %s", rows[0].ID, rows[i].ID)
			}
		}
		if wins != 1 {
			t.Fatalf("%d claims created a download, want 1", wins)
		}
		row := rows[0]
		if row.Phase != download.PhaseSubmitting || row.AddIntent || row.Version != 1 || row.IndexerID == nil || *row.IndexerID != tvAcquisitionIndexer ||
			row.ReleaseSizeBytes == nil || *row.ReleaseSizeBytes != 1234 || downloadrow.DownloadTerminal(row.Phase) {
			t.Fatalf("claimed download: %+v", row)
		}
		if _, _, err := db.claimGrab(ctx, db.first.ID, tvTestRelease("other")); !errors.Is(err, store.ErrTVSlotBusy) {
			t.Errorf("second release for a busy slot: %v", err)
		}
		if _, created, err := db.claimGrab(ctx, db.second.ID, tvTestRelease("chosen")); err != nil || !created {
			t.Errorf("same release for another slot: created %t, %v", created, err)
		}
		db.Catalog.ItemSlot.UpdateOneID(db.first.ID).SetMonitored(false).ExecX(ctx)
		if again, created, err := db.claimGrab(ctx, db.first.ID, tvTestRelease("chosen")); err != nil || created || again.ID != row.ID {
			t.Errorf("repeat after unmonitoring: created %t, %v", created, err)
		}
		db.Catalog.ItemSlot.UpdateOneID(db.first.ID).SetMonitored(true).ExecX(ctx)

		// Failure releases the slot for another release, not for the same one.
		row = db.mustObserve(t, row, store.TVObservation{Phase: download.PhaseFailed, Detail: "nzb_fetch_unavailable"})
		if !downloadrow.DownloadTerminal(row.Phase) {
			t.Fatalf("failed download holds its slot")
		}
		if _, _, err := db.claimGrab(ctx, db.first.ID, tvTestRelease("chosen")); !errors.Is(err, store.ErrTVReleaseUsed) {
			t.Errorf("failed release selected again: %v", err)
		}
		unsized := tvTestRelease("other")
		unsized.Protocol, unsized.SizeBytes = "", 0
		if next, created, err := db.claimGrab(ctx, db.first.ID, unsized); err != nil || !created || next.ReleaseSizeBytes != nil {
			t.Errorf("replacement: %+v, created %t, %v", next, created, err)
		}
	})
}

func TestClaimTVAddIntentOnce(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		row, _, err := db.claimGrab(ctx, db.first.ID, tvTestRelease("chosen"))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := db.observe(ctx, row.ID, row.Version, store.TVObservation{Phase: download.PhaseDownloading}); !errors.Is(err, store.ErrTVAddIntentRequired) {
			t.Errorf("downloading without an intent: %v", err)
		}
		// A retried preflight advances the version, which fences older readers.
		current := db.mustObserve(t, row, store.TVObservation{Phase: download.PhaseSubmitting, Detail: "nzb_fetch_unavailable"})
		if _, err := db.claimIntent(ctx, row.ID, row.Version); !errors.Is(err, store.ErrTVDownloadStale) {
			t.Errorf("stale intent: %v", err)
		}

		// Claim on the catalog client as well: the compare-and-swap must hold
		// without the writer lock that Transact takes.
		const writers = 6
		errs := make([]error, writers)
		var group sync.WaitGroup
		for i := range writers {
			group.Go(func() {
				if i%2 == 0 {
					_, errs[i] = db.claimIntent(ctx, row.ID, current.Version)
				} else {
					_, errs[i] = ClaimTVAddIntent(ctx, &store.Tx{Catalog: db.Catalog}, row.ID, current.Version)
				}
			})
		}
		group.Wait()
		won := 0
		for _, err := range errs {
			if err == nil {
				won++
			} else if !errors.Is(err, store.ErrTVAddIntentUsed) {
				t.Errorf("losing claim: %v", err)
			}
		}
		if won != 1 {
			t.Fatalf("%d add intents were claimed, want 1", won)
		}
		claimed := db.Catalog.Download.GetX(ctx, row.ID)
		if !claimed.AddIntent || claimed.Version != current.Version+1 {
			t.Fatalf("claimed intent: %+v", claimed)
		}
		if _, err := db.claimIntent(ctx, row.ID, claimed.Version); !errors.Is(err, store.ErrTVAddIntentUsed) {
			t.Errorf("claim with the current version: %v", err)
		}
		// An unknown outcome does not allow another add.
		unknown := db.mustObserve(t, claimed, store.TVObservation{Phase: download.PhaseSubmissionUnknown, Detail: "add_response_unknown"})
		if _, err := db.claimIntent(ctx, row.ID, unknown.Version); !errors.Is(err, store.ErrTVAddIntentUsed) {
			t.Errorf("claim after an unknown outcome: %v", err)
		}
		if _, err := db.claimIntent(ctx, "unknown", 1); !ent.IsNotFound(err) {
			t.Errorf("unknown download: %v", err)
		}
	})
}

func TestRecordTVObservation(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		row := db.mustDownload(t, "chosen")
		held := store.TVObservation{Phase: download.PhaseDuplicateHeld, Detail: "duplicate_acknowledged", HeldClientID: "HELD"}
		stale := row.Version
		row = db.mustObserve(t, row, held)
		if _, _, err := db.observe(ctx, row.ID, stale, held); !errors.Is(err, store.ErrTVDownloadStale) {
			t.Errorf("stale observation: %v", err)
		}
		// Observing the known held ID does not make it the download's own ID.
		held.HeldClientID, held.ClientID = "", "HELD"
		if same, changed, err := db.observe(ctx, row.ID, row.Version, held); err != nil || changed || same.Version != row.Version || same.ClientID != "" {
			t.Errorf("repeated observation: %+v, changed %t, %v", same, changed, err)
		}
		row = db.mustObserve(t, row, store.TVObservation{Phase: download.PhaseDownloading, Detail: "queue_observed", ClientID: "NZB-1"})
		row = db.mustObserve(t, row, store.TVObservation{Phase: download.PhaseSubmissionUnknown, Detail: "marker_absent"})
		if row.ClientID != "NZB-1" || row.HeldClientID != "HELD" {
			t.Errorf("client IDs were lost: %+v", row)
		}
		for _, phase := range []download.Phase{download.PhaseSubmitting, download.PhaseImported} {
			if _, _, err := db.observe(ctx, row.ID, row.Version, store.TVObservation{Phase: phase}); !errors.Is(err, store.ErrTVTransitionForbidden) {
				t.Errorf("%s to %s: %v", row.Phase, phase, err)
			}
		}
		if _, _, err := db.observe(ctx, row.ID, row.Version, store.TVObservation{Phase: "unknown"}); err == nil {
			t.Error("an unknown phase was recorded")
		}
		row = db.mustObserve(t, row, store.TVObservation{Phase: download.PhaseFailed, Detail: "history_failed"})
		if !downloadrow.DownloadTerminal(row.Phase) {
			t.Errorf("failed download holds its slot")
		}
		for _, phase := range []download.Phase{download.PhaseFailed, download.PhaseDownloading, download.PhaseImporting} {
			if _, _, err := db.observe(ctx, row.ID, row.Version, store.TVObservation{Phase: phase}); !errors.Is(err, store.ErrTVTransitionForbidden) {
				t.Errorf("failed to %s: %v", phase, err)
			}
		}
	})
}

func TestTVImportJournalIsWrittenOnce(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		row := db.mustDownload(t, "chosen")
		journal := store.TVImportJournal{RootFolderID: tvAcquisitionRoot, SourcePath: "bonnyread-tv/x/a.mkv",
			LibraryPath: "tvdb-900/Season 1/a.mkv", SHA256: strings.Repeat("a", 64)}
		importing := func(journal *store.TVImportJournal) store.TVObservation {
			return store.TVObservation{Phase: download.PhaseImporting, Detail: "history_completed", ClientID: "NZB-1", Journal: journal}
		}
		if _, _, err := db.observe(ctx, row.ID, row.Version, importing(nil)); !errors.Is(err, store.ErrTVJournalRequired) {
			t.Errorf("import without a journal: %v", err)
		}
		for name, mutate := range map[string]func(*store.TVImportJournal){
			"no root":          func(j *store.TVImportJournal) { j.RootFolderID = "" },
			"another root":     func(j *store.TVImportJournal) { j.RootFolderID = "unknown" },
			"no source":        func(j *store.TVImportJournal) { j.SourcePath = "" },
			"absolute source":  func(j *store.TVImportJournal) { j.SourcePath = "/x/a.mkv" },
			"escaping library": func(j *store.TVImportJournal) { j.LibraryPath = "../a.mkv" },
			"no digest":        func(j *store.TVImportJournal) { j.SHA256 = "" },
			"negative size":    func(j *store.TVImportJournal) { j.SizeBytes = -1 },
		} {
			invalid := journal
			mutate(&invalid)
			if _, _, err := db.observe(ctx, row.ID, row.Version, importing(&invalid)); !errors.Is(err, store.ErrTVJournalInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}
		early := store.TVObservation{Phase: download.PhaseDownloading, Journal: &journal}
		if _, _, err := db.observe(ctx, row.ID, row.Version, early); !errors.Is(err, store.ErrTVJournalInvalid) {
			t.Errorf("journal before import: %v", err)
		}

		row = db.mustObserve(t, row, importing(&journal))
		if again, changed, err := db.observe(ctx, row.ID, row.Version, importing(&journal)); err != nil || changed || again.Version != row.Version {
			t.Errorf("same journal: changed %t, %v", changed, err)
		}
		other := journal
		other.LibraryPath = "tvdb-900/Season 1/b.mkv"
		if _, _, err := db.observe(ctx, row.ID, row.Version, importing(&other)); !errors.Is(err, store.ErrTVJournalImmutable) {
			t.Errorf("another journal: %v", err)
		}
		if _, _, err := db.observe(ctx, row.ID, row.Version, store.TVObservation{Phase: download.PhaseDownloading}); !errors.Is(err, store.ErrTVTransitionForbidden) {
			t.Errorf("client observation during import: %v", err)
		}

		// A blocked import resumes with its journal, then releases the slot.
		row = db.mustObserve(t, row, store.TVObservation{Phase: download.PhaseImportBlocked, Detail: "library_path_conflict"})
		if _, _, err := db.observe(ctx, row.ID, row.Version, importing(&other)); !errors.Is(err, store.ErrTVJournalImmutable) {
			t.Errorf("another journal after a block: %v", err)
		}
		row = db.mustObserve(t, row, importing(nil))
		if downloadrow.DownloadTerminal(row.Phase) {
			t.Error("import released the slot early")
		}
		// Only CompleteTVImport finishes an import.
		if _, _, err := db.observe(ctx, row.ID, row.Version, store.TVObservation{Phase: download.PhaseImported, Detail: "library_file_recorded"}); !errors.Is(err, store.ErrTVTransitionForbidden) {
			t.Errorf("imported without a library file: %v", err)
		}
		db.wantNothingRecorded(t, "observed as imported", row)
		row, _, err := db.completeImport(ctx, row.ID, row.Version)
		if err != nil {
			t.Fatal(err)
		}
		if !downloadrow.DownloadTerminal(row.Phase) || row.RootFolderID == nil || *row.RootFolderID != journal.RootFolderID || row.SourcePath != journal.SourcePath ||
			row.LibraryPath != journal.LibraryPath || row.Sha256 != journal.SHA256 || row.SizeBytes != 0 || row.ClientID != "NZB-1" {
			t.Fatalf("imported download: %+v", row)
		}
		if _, _, err := db.claimGrab(ctx, db.first.ID, tvTestRelease("chosen")); !errors.Is(err, store.ErrTVReleaseUsed) {
			t.Errorf("imported release selected again: %v", err)
		}
	})
}

// Sanitized backups blank the NZB URL and keep the state and journal.
func TestRestoredTVDownloadIsFrozen(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		journal := &store.TVImportJournal{RootFolderID: tvAcquisitionRoot, SourcePath: "bonnyread-tv/x/a.mkv",
			LibraryPath: "tvdb-900/Season 1/a.mkv", SHA256: strings.Repeat("a", 64), SizeBytes: 1}
		row, _, err := db.claimGrab(ctx, db.first.ID, tvTestRelease("chosen"))
		if err != nil {
			t.Fatal(err)
		}
		setURL := func(url string) {
			t.Helper()
			if _, err := db.State.DB.ExecContext(ctx, store.Bind(db.IsPostgres(), "UPDATE downloads SET nzb_url = ? WHERE id = ?"), url, row.ID); err != nil {
				t.Fatal(err)
			}
		}
		// frozen blanks the URL, tries every command, then restores the URL.
		frozen := func() {
			t.Helper()
			url := row.NzbURL
			setURL("")
			before := db.Catalog.Download.GetX(ctx, row.ID)
			if err := store.CheckTVDownloadResumable(before); !errors.Is(err, store.ErrTVDownloadRestored) {
				t.Errorf("%s is resumable: %v", row.Phase, err)
			}
			if _, err := db.claimIntent(ctx, row.ID, row.Version); !errors.Is(err, store.ErrTVDownloadRestored) {
				t.Errorf("%s add intent: %v", row.Phase, err)
			}
			for _, phase := range []download.Phase{download.PhaseSubmitting, download.PhaseSubmissionUnknown, download.PhaseDownloading,
				download.PhaseDuplicateHeld, download.PhaseImportBlocked, download.PhaseImporting, download.PhaseImported, download.PhaseFailed} {
				next := store.TVObservation{Phase: phase, Detail: "changed", ClientID: "NZB-2"}
				if phase == download.PhaseImporting {
					next.Journal = journal
				}
				if _, _, err := db.observe(ctx, row.ID, row.Version, next); !errors.Is(err, store.ErrTVDownloadRestored) {
					t.Errorf("%s to %s: %v", row.Phase, phase, err)
				}
			}
			if _, _, err := db.claimGrab(ctx, db.first.ID, tvTestRelease("chosen")); !errors.Is(err, store.ErrTVDownloadRestored) {
				t.Errorf("%s selected again: %v", row.Phase, err)
			}
			if _, _, err := db.claimGrab(ctx, db.first.ID, tvTestRelease("other")); !errors.Is(err, store.ErrTVSlotBusy) {
				t.Errorf("%s released its slot: %v", row.Phase, err)
			}
			if after := db.Catalog.Download.GetX(ctx, row.ID); after.String() != before.String() {
				t.Errorf("restored row changed:\n%s\nwant\n%s", after, before)
			}
			setURL(url)
		}
		frozen()
		if row, err = db.claimIntent(ctx, row.ID, row.Version); err != nil {
			t.Fatal(err)
		}
		frozen()
		row = db.mustObserve(t, row, store.TVObservation{Phase: download.PhaseImporting, Journal: journal})
		frozen()
	})
}

// The commands share the caller's fence, River job and transaction.
func TestTVObservationSharesFenceAndQueue(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx, cancel := context.WithTimeout(t.Context(), conformanceDeadline)
		defer cancel()
		var db tvAcquisitionFixture
		var row *ent.Download
		rollback := errors.New("reject transaction")
		done := make(chan error, 1)
		// River completes a job only from inside its worker.
		attempt := func(ctx context.Context, job *river.Job[conformanceJob]) error {
			subject := fmt.Sprintf("tv-slot:%d", db.first.ID)
			old, err := db.Claim(ctx, subject, job.JobRow)
			if err != nil {
				return err
			}
			current, err := db.Claim(ctx, subject, job.JobRow)
			if err != nil {
				return err
			}
			record := func(fence store.Fence, fail error) error {
				return store.Complete(ctx, db.Store, fence, job, func(tx *store.Tx) error {
					if _, _, err := RecordTVObservation(ctx, tx, row.ID, row.Version, store.TVObservation{Phase: download.PhaseDownloading,
						Detail: "add_acknowledged", ClientID: "NZB-1"}); err != nil {
						return err
					}
					_, err := db.Queue.InsertTx(ctx, tx.SQL, conformanceJob{Target: "observe"}, &river.InsertOpts{ScheduledAt: time.Now().Add(time.Hour)})
					return errors.Join(err, fail)
				})
			}
			if err := record(old, nil); !errors.Is(err, store.ErrStaleClaim) {
				return fmt.Errorf("stale fence: %v", err)
			}
			if err := record(current, rollback); !errors.Is(err, rollback) {
				return fmt.Errorf("rejected transaction: %v", err)
			}
			after, err := db.Catalog.Download.Get(ctx, row.ID)
			if err != nil {
				return err
			}
			if jobs := db.jobs(t); after.Version != row.Version || after.Phase != row.Phase || len(jobs) != 1 {
				return fmt.Errorf("refused observations left %+v and jobs %v", after, jobs)
			}
			return record(current, nil)
		}
		db = openTVAcquisitionQueue(t, config, &conformanceWorker{timeout: conformanceDeadline,
			run: func(ctx context.Context, job *river.Job[conformanceJob]) error {
				err := attempt(ctx, job)
				done <- err
				if err != nil {
					return river.JobCancel(err)
				}
				return nil
			}})
		row = db.mustDownload(t, "chosen")
		if _, err := db.Queue.Insert(ctx, conformanceJob{Target: row.ID}, nil); err != nil {
			t.Fatal(err)
		}
		startConformanceQueue(t, ctx, db.Store)
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		after, jobs := db.Catalog.Download.GetX(ctx, row.ID), db.jobs(t)
		followed := slices.ContainsFunc(jobs, func(args string) bool { return strings.Contains(args, `"observe"`) })
		if after.Phase != download.PhaseDownloading || after.ClientID != "NZB-1" || !followed {
			t.Fatalf("recorded %+v with jobs %v", after, jobs)
		}
	})
}
