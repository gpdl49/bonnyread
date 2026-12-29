package housekeeping

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestDownloadHistoryRetention(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			ctx := context.Background()
			var database store.DatabaseConfig
			if backend == "postgres" {
				database = store.PostgreSQL(storetest.PostgresDSN(t))
			}
			db, err := store.OpenConfigured(ctx, t.TempDir(), database, store.BackupOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })

			now := time.Now().UTC()
			before := now.Add(-DefaultHistoryRetention)
			long := before.Add(-time.Hour)
			add := func(id string, phase download.Phase, retention download.Retention, changed time.Time) {
				t.Helper()
				if err := db.Catalog.Download.Create().SetID(id).SetReleaseTitle(id).SetReleaseID(id).SetNzbURL("https://indexer.invalid/" + id).
					SetPhase(phase).SetRetention(retention).SetCreatedAt(changed).SetUpdatedAt(changed).Exec(ctx); err != nil {
					t.Fatal(err)
				}
				if err := db.Catalog.DownloadEvent.Create().SetDownloadID(id).SetType("policy").Exec(ctx); err != nil {
					t.Fatal(err)
				}
			}
			add("expired", download.PhaseImported, download.RetentionRemoved, long)
			add("recent", download.PhaseImported, download.RetentionRemoved, now)
			add("seeding", download.PhaseImported, download.RetentionSeeding, long)
			add("blocked", download.PhaseImportBlocked, download.RetentionNone, long)

			ids, err := ExpiredHistory(ctx, db.Catalog, before)
			if err != nil || !slices.Equal(ids, []string{"expired"}) {
				t.Fatalf("expired = %v, %v", ids, err)
			}
			deleteAll := func(compact Compact) (n int, err error) {
				err = db.Transact(ctx, func(tx *store.Tx) error {
					n, err = DeleteHistory(ctx, tx, []string{"expired", "recent", "seeding", "blocked"}, before, compact)
					return err
				})
				return n, err
			}
			if _, err := deleteAll(nil); !errors.Is(err, errNoHistory) {
				t.Fatalf("without a history: %v", err)
			}
			var compacted []string
			n, err := deleteAll(func(_ context.Context, _ *store.Tx, row *ent.Download, events []*ent.DownloadEvent) error {
				compacted = append(compacted, row.ID)
				if len(events) != 1 {
					t.Errorf("events = %d", len(events))
				}
				return nil
			})
			if err != nil || n != 1 || !slices.Equal(compacted, []string{"expired"}) {
				t.Fatalf("deleted = %d %v, %v", n, compacted, err)
			}
			if count, err := db.Catalog.Download.Query().Count(ctx); err != nil || count != 3 {
				t.Fatalf("downloads = %d, %v", count, err)
			}
			if count, err := db.Catalog.DownloadEvent.Query().Count(ctx); err != nil || count != 3 {
				t.Fatalf("events = %d, %v", count, err)
			}
		})
	}
}
