package repo

import (
	"errors"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// The DLD-042 table allows the listed transitions and rejects the rest;
// imported, failed and abandoned are terminal (DLD-040).
func TestDownloadPhaseTable(t *testing.T) {
	allowed := [][2]download.Phase{
		{download.PhaseSubmitting, download.PhaseDownloading},
		{download.PhaseSubmitting, download.PhaseAbandoned},
		{download.PhaseDownloading, download.PhaseExtracting},
		{download.PhaseDownloading, download.PhaseProcessing},
		{download.PhaseExtracting, download.PhaseImportBlocked},
		{download.PhaseProcessing, download.PhaseImporting},
		{download.PhaseImporting, download.PhaseImporting},
		{download.PhaseImportBlocked, download.PhaseImporting},
		{download.PhaseSubmissionUnknown, download.PhaseImporting},
		{download.PhaseImportBlocked, download.PhaseDuplicateHeld},
		{download.PhaseExtracting, download.PhaseAbandoned},
	}
	for _, pair := range allowed {
		if !downloadrow.DownloadPhaseAllowed(pair[0], pair[1]) {
			t.Errorf("%s → %s rejected", pair[0], pair[1])
		}
	}
	rejected := [][2]download.Phase{
		{download.PhaseImported, download.PhaseImporting},
		{download.PhaseFailed, download.PhaseDownloading},
		{download.PhaseAbandoned, download.PhaseDownloading},
		{download.PhaseSubmitting, download.PhaseImported},
		{download.PhaseDownloading, download.PhaseImported},
		{download.PhaseProcessing, download.PhaseExtracting},
		{download.PhaseDownloading, download.PhaseDownloading},
	}
	for _, pair := range rejected {
		if downloadrow.DownloadPhaseAllowed(pair[0], pair[1]) {
			t.Errorf("%s → %s allowed", pair[0], pair[1])
		}
	}
	for _, pair := range [][2]download.Retention{
		{download.RetentionNone, download.RetentionActive}, {download.RetentionActive, download.RetentionSeeding},
		{download.RetentionSeeding, download.RetentionStopped}, {download.RetentionStopped, download.RetentionRemoved},
		{download.RetentionRemoved, download.RetentionVanished},
	} {
		if !DownloadRetentionAllowed(pair[0], pair[1]) {
			t.Errorf("retention %s → %s rejected", pair[0], pair[1])
		}
	}
	for _, pair := range [][2]download.Retention{
		{download.RetentionNone, download.RetentionSeeding}, {download.RetentionRemoved, download.RetentionActive},
		{download.RetentionActive, download.RetentionStopped},
	} {
		if DownloadRetentionAllowed(pair[0], pair[1]) {
			t.Errorf("retention %s → %s allowed", pair[0], pair[1])
		}
	}
}

// Every writer goes through the DLD-042 table: the catalog hook rejects a
// disallowed phase write on single and bulk updates, and TransitionDownload
// is a CAS on (id, version, phase) that bumps version (DLD-043).
func TestDownloadPhaseWritesFollowTheTable(t *testing.T) {
	eachDatabase(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		create := func(id string, phase download.Phase) *ent.Download {
			return s.Catalog.Download.Create().SetID(id).SetReleaseTitle("R").SetReleaseID("r-" + id).
				SetNzbURL("https://indexer.invalid/" + id).SetPhase(phase).SaveX(ctx)
		}
		done := create("done", download.PhaseImported)
		if err := s.Catalog.Download.UpdateOne(done).SetPhase(download.PhaseImporting).Exec(ctx); !errors.Is(err, downloadrow.ErrDownloadTransition) {
			t.Fatalf("imported → importing: %v", err)
		}
		if err := s.Catalog.Download.Update().Where(download.IDEQ("done")).SetPhase(download.PhaseDownloading).Exec(ctx); !errors.Is(err, downloadrow.ErrDownloadTransition) {
			t.Fatalf("bulk imported → downloading: %v", err)
		} else if err.Error() != "download transition not allowed: download done imported → downloading" {
			t.Fatalf("bulk transition did not identify the source phase: %v", err)
		}
		// Rewriting the current phase is not a transition.
		if err := s.Catalog.Download.UpdateOne(done).SetPhase(download.PhaseImported).SetDetail("again").Exec(ctx); err != nil {
			t.Fatalf("imported → imported: %v", err)
		}

		active := create("active", download.PhaseDownloading)
		now := time.Now().UTC()
		if active.PhaseEnteredAt == nil || active.PhaseEnteredAt.After(now) {
			t.Fatalf("create did not record the phase: %+v", active.PhaseEnteredAt)
		}
		err = s.Transact(ctx, func(tx *store.Tx) error {
			return downloadrow.TransitionDownload(ctx, tx.Catalog, active.ID, active.Version, download.PhaseDownloading, download.PhaseExtracting, "extraction_needed")
		})
		if err != nil {
			t.Fatal(err)
		}
		row := s.Catalog.Download.GetX(ctx, active.ID)
		if row.Phase != download.PhaseExtracting || row.Version != active.Version+1 || row.Detail != "extraction_needed" {
			t.Fatalf("after transition: %+v", row)
		}
		if row.PhaseEnteredAt == nil || row.PhaseEnteredAt.Before(now.Truncate(time.Millisecond)) {
			t.Fatalf("transition did not record the phase: %+v", row.PhaseEnteredAt)
		}
		// The old version no longer matches.
		err = s.Transact(ctx, func(tx *store.Tx) error {
			return downloadrow.TransitionDownload(ctx, tx.Catalog, active.ID, active.Version, download.PhaseExtracting, download.PhaseImporting, "")
		})
		if !errors.Is(err, downloadrow.ErrDownloadMoved) {
			t.Fatalf("stale CAS: %v", err)
		}
		err = s.Transact(ctx, func(tx *store.Tx) error {
			return downloadrow.TransitionDownload(ctx, tx.Catalog, row.ID, row.Version, download.PhaseExtracting, download.PhaseDownloading, "")
		})
		if !errors.Is(err, downloadrow.ErrDownloadTransition) {
			t.Fatalf("extracting → downloading: %v", err)
		}

		// ChangeDownload: an observation keeps the phase and bumps version.
		change := func(row *ent.Download, from, to download.Phase, set func(*ent.DownloadUpdateOne)) (got *ent.Download, err error) {
			err = s.Transact(ctx, func(tx *store.Tx) error {
				got, err = downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, from, to, set)
				return err
			})
			return got, err
		}
		observed, err := change(row, download.PhaseExtracting, download.PhaseExtracting, func(u *ent.DownloadUpdateOne) { u.SetDetail("unpacking") })
		if err != nil || observed.Phase != download.PhaseExtracting || observed.Version != row.Version+1 || observed.Detail != "unpacking" {
			t.Fatalf("observation = %+v, %v", observed, err)
		}
		if observed.PhaseEnteredAt == nil || !observed.PhaseEnteredAt.Equal(*row.PhaseEnteredAt) {
			t.Fatalf("observation reset the phase clock: %+v", observed.PhaseEnteredAt)
		}
		// An extra predicate that no longer holds is a miss too.
		if _, err := change(observed, download.PhaseExtracting, download.PhaseExtracting, func(u *ent.DownloadUpdateOne) {
			u.Where(download.AddIntentEQ(true))
		}); !errors.Is(err, downloadrow.ErrDownloadMoved) {
			t.Fatalf("unmet predicate: %v", err)
		}
		// The CAS checks the phase as well as the version.
		if _, err := change(observed, download.PhaseDownloading, download.PhaseFailed, nil); !errors.Is(err, downloadrow.ErrDownloadMoved) {
			t.Fatalf("wrong from phase: %v", err)
		}
		if _, err := change(observed, download.PhaseExtracting, download.PhaseSubmitting, nil); !errors.Is(err, downloadrow.ErrDownloadTransition) {
			t.Fatalf("extracting → submitting: %v", err)
		}
		failed, err := change(observed, download.PhaseExtracting, download.PhaseFailed, func(u *ent.DownloadUpdateOne) { u.SetDetail("bad_archive") })
		if err != nil || failed.Phase != download.PhaseFailed || failed.FailedAt == nil || failed.Version != observed.Version+1 {
			t.Fatalf("failed = %+v, %v", failed, err)
		}

		bulk := create("bulk", download.PhaseDownloading)
		alreadyExtracting := create("already-extracting", download.PhaseExtracting)
		// Use a known old value so a writer cannot pass by preserving it.
		old := now.Add(-time.Hour)
		if err := s.Catalog.Download.UpdateOneID(bulk.ID).SetPhaseEnteredAt(old).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		count, err := s.Catalog.Download.Update().Where(download.IDIn(bulk.ID, alreadyExtracting.ID)).
			SetPhase(download.PhaseExtracting).Save(ctx)
		if err != nil || count != 2 {
			t.Fatalf("mixed bulk extraction transition: %d rows, %v", count, err)
		}
		entered := s.Catalog.Download.GetX(ctx, bulk.ID).PhaseEnteredAt
		if entered == nil || !entered.After(old) {
			t.Fatalf("bulk phase change without a new phase clock: %+v", entered)
		}

		alreadyPending := create("already-pending", download.PhaseImported)
		newRemoval := create("new-removal", download.PhaseImported)
		if err := s.Catalog.Download.UpdateOneID(alreadyPending.ID).SetRemoval(download.RemovalRemove).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		count, err = s.Catalog.Download.Update().Where(download.IDIn(alreadyPending.ID, newRemoval.ID)).
			SetRemoval(download.RemovalRemoveData).Save(ctx)
		if err != nil || count != 2 {
			t.Fatalf("mixed bulk removal: %d rows, %v", count, err)
		}
		pending := s.Catalog.Download.GetX(ctx, newRemoval.ID)
		if pending.CleanupPendingSince == nil {
			t.Fatal("mixed bulk removal did not start the cleanup clock")
		}
	})
}

// A managed item missing from 3 consecutive complete snapshots spanning 3
// minutes vanishes: abandoned(vanished) while downloading, retention
// vanished once past downloading. A sighting resets the counter (DLD-039).
func TestDownloadVanishRule(t *testing.T) {
	eachDatabase(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		create := func(id string, phase download.Phase, retention download.Retention) {
			s.Catalog.Download.Create().SetID(id).SetReleaseTitle("R").SetReleaseID("r-" + id).
				SetNzbURL("https://indexer.invalid/" + id).SetPhase(phase).SetRetention(retention).ExecX(ctx)
		}
		create("active", download.PhaseDownloading, download.RetentionActive)
		create("seeding", download.PhaseImported, download.RetentionSeeding)
		start := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
		absent := func(id string, at time.Time) bool {
			t.Helper()
			var vanished bool
			if err := s.Transact(ctx, func(tx *store.Tx) (err error) {
				row := tx.Catalog.Download.GetX(ctx, id)
				vanished, err = RecordDownloadAbsence(ctx, tx, id, row.Version, at)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return vanished
		}
		// Three misses inside 3 minutes are not enough; a fourth after the
		// span is.
		for i, at := range []time.Time{start, start.Add(time.Minute), start.Add(2 * time.Minute)} {
			if absent("active", at) {
				t.Fatalf("vanished after miss %d", i+1)
			}
		}
		if row := s.Catalog.Download.GetX(ctx, "active"); row.AbsentPolls != 3 || row.AbsentSince == nil || !row.AbsentSince.Equal(start) {
			t.Fatalf("counter = %d since %v", row.AbsentPolls, row.AbsentSince)
		}
		if !absent("active", start.Add(3*time.Minute)) {
			t.Fatal("not vanished after 4 misses over 3 minutes")
		}
		row := s.Catalog.Download.GetX(ctx, "active")
		if row.Phase != download.PhaseAbandoned || row.Detail != DetailVanished || row.Retention != download.RetentionVanished ||
			row.AbsentPolls != 0 || row.AbsentSince != nil {
			t.Fatalf("vanished download = %+v", row)
		}
		// Past downloading only retention changes.
		absent("seeding", start)
		absent("seeding", start.Add(2*time.Minute))
		if err := s.Transact(ctx, func(tx *store.Tx) error { return ClearDownloadAbsence(ctx, tx, "seeding") }); err != nil {
			t.Fatal(err)
		}
		if row := s.Catalog.Download.GetX(ctx, "seeding"); row.AbsentPolls != 0 || row.AbsentSince != nil {
			t.Fatalf("sighting kept the counter: %d", row.AbsentPolls)
		}
		for _, at := range []time.Time{start.Add(10 * time.Minute), start.Add(11 * time.Minute)} {
			absent("seeding", at)
		}
		if !absent("seeding", start.Add(13*time.Minute)) {
			t.Fatal("seeding download not vanished")
		}
		row = s.Catalog.Download.GetX(ctx, "seeding")
		if row.Phase != download.PhaseImported || row.Retention != download.RetentionVanished {
			t.Fatalf("vanished seeding download = %+v", row)
		}
		// No blocklist entry or search follows.
		if n := s.Catalog.Blocklist.Query().CountX(ctx); n != 0 {
			t.Errorf("blocklist entries = %d", n)
		}
		if n := s.Catalog.Search.Query().CountX(ctx); n != 0 {
			t.Errorf("searches = %d", n)
		}
	})
}
