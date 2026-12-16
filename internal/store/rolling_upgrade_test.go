package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/store/storetest"
)

type rollingUpgradeArgs struct{}

func (rollingUpgradeArgs) Kind() string { return "rolling_upgrade_probe" }

func TestPostgresRollingUpgrade(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	config := PostgreSQL(storetest.PostgresDSN(t))
	open := func() *Store {
		t.Helper()
		node, err := OpenConfigured(ctx, t.TempDir(), config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = node.Close() })
		return node
	}
	old := open()
	startWorker := func(node *Store, queue string) {
		t.Helper()
		// Each node owns a probe queue so an assertion requires an actual
		// claim by that node rather than two jobs completed by one node.
		workers := river.NewWorkers()
		river.AddWorker(workers, &rollingUpgradeWorker{node: node})
		if err := node.ConfigureQueue(workers, queue); err != nil {
			t.Fatal(err)
		}
		if err := node.Queue.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := node.Queue.StopAndCancel(stop); err != nil {
				t.Error(err)
			}
		})
	}
	probe := func(node *Store, queue string) {
		t.Helper()
		if n, err := node.Catalog.QualityProfile.Query().Count(ctx); err != nil || n != 1 {
			t.Fatalf("%s catalog read: count=%d, err=%v", queue, n, err)
		}
		insert, err := node.Queue.Insert(ctx, rollingUpgradeArgs{}, &river.InsertOpts{Queue: queue})
		if err != nil {
			t.Fatal(err)
		}
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for {
			job, err := node.Queue.JobGet(ctx, insert.Job.ID)
			if err != nil {
				t.Fatal(err)
			}
			if job.State == rivertype.JobStateCompleted {
				if job.Attempt != 1 {
					t.Fatalf("%s probe attempts = %d, want 1", queue, job.Attempt)
				}
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("%s did not complete its probe: %v", queue, ctx.Err())
			case <-tick.C:
			}
		}
	}

	startWorker(old, "rolling_old")
	probe(old, "rolling_old")
	next := open()
	dir, err := catalogMigrationDir(dialect.Postgres)
	if err != nil {
		t.Fatal(err)
	}
	addSyntheticMigration(t, dir, "20990101000000_next.sql", "ALTER TABLE quality_profiles ADD COLUMN rollout_probe text;")
	// Run the same Atlas execution and ledger writes as startup, with a
	// synthetic newer directory because there is no previous P1 binary.
	if err := migrateCatalogDir(ctx, next.State.DB, dialect.Postgres, "", dir); err != nil {
		t.Fatal(err)
	}
	startWorker(next, "rolling_next")
	if _, err := next.State.DB.ExecContext(ctx, "UPDATE quality_profiles SET rollout_probe = 'new'"); err != nil {
		t.Fatal(err)
	}
	probe(old, "rolling_old")
	probe(next, "rolling_next")

	// Startup with the old manifest must tolerate the now-unknown migration.
	restarted := open()
	startWorker(restarted, "rolling_restart")
	probe(restarted, "rolling_restart")

	addSyntheticMigration(t, dir, "20990102000000_contract.sql", "-- bonnyread: D25 obsolete fixture\nALTER TABLE quality_profiles DROP COLUMN rollout_probe;")
	if err := migrateCatalogDir(ctx, next.State.DB, dialect.Postgres, "", dir); err != nil {
		t.Fatal(err)
	}
	refused, err := OpenConfigured(ctx, t.TempDir(), config, BackupOptions{})
	if err == nil {
		refused.Close()
		t.Fatal("older startup accepted an unknown contract migration")
	}
	if !strings.Contains(err.Error(), "20990102000000") {
		t.Fatalf("unexpected startup rejection: %v", err)
	}
}

type rollingUpgradeWorker struct {
	river.WorkerDefaults[rollingUpgradeArgs]
	node *Store
}

func (w *rollingUpgradeWorker) Work(ctx context.Context, job *river.Job[rollingUpgradeArgs]) error {
	claim, err := w.node.Claim(ctx, job.Queue, job.JobRow)
	if err != nil {
		return err
	}
	return Complete(ctx, w.node, claim, job, func(tx *Tx) error {
		return tx.Publish(ctx, "test", "rolling_upgrade_probe", job.Queue)
	})
}

func addSyntheticMigration(t *testing.T, dir *migrate.MemDir, name, sql string) {
	t.Helper()
	if err := dir.WriteFile(name, []byte(sql)); err != nil {
		t.Fatal(err)
	}
	sum, err := dir.Checksum()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.WriteSumFile(dir, sum); err != nil {
		t.Fatal(err)
	}
}
