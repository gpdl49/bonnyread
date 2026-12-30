package downloads

import (
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func eachHealthDatabase(t *testing.T, run func(*testing.T, store.DatabaseConfig)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { run(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { run(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

func requireHealthOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func createHealthDownload(t *testing.T, db *store.Store, id string, phase download.Phase, since time.Time) *ent.Download {
	t.Helper()
	row, err := db.Catalog.Download.Create().SetID(id).SetReleaseTitle("fixture").SetReleaseID(id).
		SetNzbURL("https://indexer.invalid/private").SetPhase(phase).SetPhaseEnteredAt(since).
		SetProcessingDeadline(since.Add(2 * time.Hour)).Save(t.Context())
	requireHealthOK(t, err)
	return row
}

func TestDownloadHealthPhaseCeilings(t *testing.T) {
	eachHealthDatabase(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
		requireHealthOK(t, err)
		t.Cleanup(func() { _ = db.Close() })
		for _, test := range []struct {
			phase   download.Phase
			ceiling time.Duration
		}{
			{download.PhaseSubmitting, 30 * time.Minute},
			{download.PhaseExtracting, 12 * time.Hour},
			{download.PhaseImporting, 24 * time.Hour},
			{download.PhaseProcessing, 3 * time.Hour},
		} {
			t.Run(string(test.phase), func(t *testing.T) {
				start := time.Now().UTC().Truncate(time.Second)
				row := createHealthDownload(t, db, string(test.phase), test.phase, start)
				defer db.Catalog.Download.DeleteOneID(row.ID).Exec(ctx)
				now := start.Add(test.ceiling)
				// An unrelated observation can write later than the phase
				// ceiling. It must not restart the phase clock.
				requireHealthOK(t, db.Catalog.Download.UpdateOneID(row.ID).
					SetClientID("new-observation").SetUpdatedAt(now).AddVersion(1).Exec(ctx))
				check := HealthCheck{Store: db, Now: func() time.Time { return now }}
				issues, err := check.Run(ctx)
				requireHealthOK(t, err)
				if len(issues) != 0 {
					t.Fatalf("at ceiling: %+v", issues)
				}
				now = now.Add(time.Second)
				issues, err = check.Run(ctx)
				requireHealthOK(t, err)
				if len(issues) != 1 || issues[0].Code != CodeUnresolved || issues[0].Args["count"] != 1 {
					t.Fatalf("after ceiling: %+v", issues)
				}
				stored := db.Catalog.Download.GetX(ctx, row.ID)
				if stored.Phase != test.phase || stored.Version != row.Version+1 || !stored.PhaseEnteredAt.Equal(start) {
					t.Fatal("health check changed Download workflow state")
				}
			})
		}
	})
}

func TestDownloadHealthRestartAndResolution(t *testing.T) {
	eachHealthDatabase(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		dir := t.TempDir()
		db, err := store.OpenConfigured(ctx, dir, config, store.BackupOptions{})
		requireHealthOK(t, err)
		defer func() { _ = db.Close() }()
		start := time.Now().UTC().Truncate(time.Second)
		now := start
		row := createHealthDownload(t, db, "unknown", download.PhaseSubmissionUnknown, start)
		newService := func() *health.Service {
			check := HealthCheck{Store: db, UnresolvedAfter: 40 * time.Minute, Now: func() time.Time { return now }}
			service, err := health.NewService(db, []health.Check{check}, health.Options{NodeID: "downloads-test", Now: check.Now})
			requireHealthOK(t, err)
			return service
		}
		run := func(service *health.Service) []*ent.HealthIssue {
			requireHealthOK(t, service.RunCheck(ctx, "download_workflow"))
			active, err := service.ListActive(ctx)
			requireHealthOK(t, err)
			return active
		}
		service := newService()
		now = start.Add(40 * time.Minute)
		if got := run(service); len(got) != 0 {
			t.Fatalf("before threshold: %+v", got)
		}
		now = now.Add(time.Second)
		found := run(service)
		if len(found) != 1 || found[0].Code != CodeUnresolved {
			t.Fatalf("after threshold: %+v", found)
		}
		opened := found[0]
		requireHealthOK(t, db.Close())
		db, err = store.OpenConfigured(ctx, dir, config, store.BackupOptions{})
		requireHealthOK(t, err)
		service = newService()
		now = now.Add(time.Minute)
		if got := run(service); len(got) != 1 || got[0].ID != opened.ID || !got[0].FirstSeen.Equal(opened.FirstSeen) {
			t.Fatalf("restart changed the open issue: %+v", got)
		}
		requireHealthOK(t, downloadrow.TransitionDownload(ctx, db.Catalog, row.ID, row.Version,
			row.Phase, download.PhaseDownloading, "marker_found"))
		if got := run(service); len(got) != 0 {
			t.Fatalf("after reconciliation: %+v", got)
		}
		for _, kind := range []string{health.EventFailed, health.EventRestored} {
			count, err := db.Catalog.Event.Query().Where(event.TypeEQ(kind)).Count(ctx)
			requireHealthOK(t, err)
			if count != 1 {
				t.Fatalf("%s count = %d, want 1", kind, count)
			}
		}
	})
}

func TestDownloadHealthStartsUnknownClockOnFirstObservation(t *testing.T) {
	eachHealthDatabase(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
		requireHealthOK(t, err)
		t.Cleanup(func() { _ = db.Close() })
		now := time.Now().UTC().Truncate(time.Second)
		row := createHealthDownload(t, db, "older-writer", download.PhaseImporting, now.Add(-7*24*time.Hour))
		before, err := db.Catalog.Download.UpdateOneID(row.ID).ClearPhaseEnteredAt().Save(ctx)
		requireHealthOK(t, err)
		check := HealthCheck{Store: db, Now: func() time.Time { return now }}
		issues, err := check.Run(ctx)
		requireHealthOK(t, err)
		after, err := db.Catalog.Download.Get(ctx, row.ID)
		requireHealthOK(t, err)
		if len(issues) != 0 || after.PhaseEnteredAt == nil || !after.PhaseEnteredAt.Equal(now) ||
			after.Version != before.Version || !after.UpdatedAt.Equal(*before.UpdatedAt) {
			t.Fatalf("unknown phase clock: issues = %+v, clock = %+v", issues, after.PhaseEnteredAt)
		}
		now = now.Add(24*time.Hour + time.Second)
		issues, err = check.Run(ctx)
		requireHealthOK(t, err)
		if len(issues) != 1 || issues[0].Code != CodeUnresolved {
			t.Fatalf("after observing an older writer for 24 hours: %+v", issues)
		}
	})
}

func TestDownloadHealthTargetChangesCleanupAndOutage(t *testing.T) {
	eachHealthDatabase(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
		requireHealthOK(t, err)
		t.Cleanup(func() { _ = db.Close() })
		start := time.Now().UTC().Truncate(time.Second)
		now := start.Add(59 * time.Minute)
		check := HealthCheck{Store: db, Now: func() time.Time { return now }, NZBFastOrigin: "https://nzbfast.example.com"}
		changed := createHealthDownload(t, db, "changed", download.PhaseDownloading, start.Add(-24*time.Hour))
		requireHealthOK(t, db.Transact(ctx, func(tx *store.Tx) error {
			if err := tx.Catalog.Download.UpdateOneID(changed.ID).SetDetail(DetailClientTargetChanged).Exec(ctx); err != nil {
				return err
			}
			return tx.Catalog.DownloadEvent.Create().SetDownloadID(changed.ID).SetAt(start).
				SetType("client_action_blocked").SetReason(DetailClientTargetChanged).SetDetail("submission").Exec(ctx)
		}))
		old := createHealthDownload(t, db, "a-old", download.PhaseImported, start)
		fresh := createHealthDownload(t, db, "z-fresh", download.PhaseImported, start)
		for _, row := range []*ent.Download{old, fresh} {
			requireHealthOK(t, db.Catalog.Download.UpdateOneID(row.ID).SetRemoval(download.RemovalRemoveData).
				SetRetention(download.RetentionActive).Exec(ctx))
		}
		requireHealthOK(t, db.Catalog.Download.UpdateOneID(old.ID).SetCleanupPendingSince(start.Add(-48*time.Hour)).
			SetRetentionDetail(DetailClientTargetChanged).Exec(ctx))
		requireHealthOK(t, db.Catalog.Download.UpdateOneID(fresh.ID).SetCleanupPendingSince(start).Exec(ctx))
		unknown := createHealthDownload(t, db, "observe", download.PhaseSubmissionUnknown, start)
		requireHealthOK(t, db.Catalog.Download.UpdateOneID(unknown.ID).SetDetail("client_observation_unavailable").Exec(ctx))
		requireHealthOK(t, db.Transact(ctx, func(tx *store.Tx) error {
			_, err := health.Apply(ctx, tx, "network", "node", []health.Issue{
				{Code: "network_degraded", Subject: configuredHealthRoute(check.NZBFastOrigin, nil, "direct", true), Severity: health.SeverityWarning},
			}, now)
			return err
		}))
		run := func() map[string]health.Issue {
			t.Helper()
			issues, err := check.Run(ctx)
			requireHealthOK(t, err)
			out := make(map[string]health.Issue)
			for _, issue := range issues {
				out[issue.Code] = issue
			}
			return out
		}
		if got := run(); len(got) != 1 || got[CodeCleanupBlocked].Args["count"] != 1 {
			t.Fatalf("before threshold: %+v", got)
		}
		now = now.Add(2 * time.Minute)
		got := run()
		if len(got) != 2 || got[CodeUnresolved].Args["count"] != 1 || got[CodeCleanupBlocked].Args["count"] != 1 {
			t.Fatalf("only the two target mismatches should report during the outage: %+v", got)
		}
		requireHealthOK(t, db.Transact(ctx, func(tx *store.Tx) error {
			_, err := health.Apply(ctx, tx, "network", "node", []health.Issue{
				{Code: "network_degraded", Subject: "other-proxy:1", Severity: health.SeverityWarning},
			}, now)
			return err
		}))
		if got := run(); got[CodeUnresolved].Args["count"] != 2 || got[CodeCleanupBlocked].Args["count"] != 2 {
			t.Fatalf("an outage on a different route suppressed these downloads: %+v", got)
		}
		check.ClientDegraded = func() (bool, bool) { return true, false }
		if got := run(); got[CodeCleanupBlocked].Args["count"] != 1 {
			t.Fatalf("client outage should suppress cleanup retries, not the target mismatch: %+v", got)
		}
		check.ClientDegraded = nil
		requireHealthOK(t, db.Catalog.Download.UpdateOneID(changed.ID).SetDetail("queue_observed").Exec(ctx))
		requireHealthOK(t, downloadrow.TransitionDownload(ctx, db.Catalog, unknown.ID, unknown.Version,
			unknown.Phase, download.PhaseDownloading, "marker_found"))
		requireHealthOK(t, db.Catalog.Download.UpdateOneID(fresh.ID).SetRetention(download.RetentionRemoved).Exec(ctx))
		if got := run(); len(got) != 1 || got[CodeCleanupBlocked].Args["count"] != 1 {
			t.Fatalf("resolved rows still reported: %+v", got)
		}
	})
}
