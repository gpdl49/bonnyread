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

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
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

// E1.5 for current TV, subtitle and request data: a node on this build keeps
// reading and writing populated rows while a newer node applies an expand
// migration to those tables, and a restart on this build tolerates it.
func TestPostgresRollingUpgradeKeepsPopulatedTVSubtitleRequestRows(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	config := PostgreSQL(storetest.PostgresDSN(t))
	db := postgresDB(t, ctx, config)
	if err := migrateCatalogDialect(ctx, db, dialect.Postgres, populatedBaseVersion); err != nil {
		t.Fatal(err)
	}
	seedPopulatedBase(t, ctx, db, true)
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
	seedPopulatedHead(t, ctx, old.Catalog)
	// Each read goes through the generated client, which names its columns,
	// as the running build's handlers and workers do.
	read := func(label string, node *Store, wantRequests, wantSubtitles int) {
		t.Helper()
		c := node.Catalog
		counts := map[string]int{
			"titles":              len(c.Title.Query().AllX(ctx)),
			"title_slots":         len(c.TitleSlot.Query().AllX(ctx)),
			"item_slots":          len(c.ItemSlot.Query().AllX(ctx)),
			"episode_infos":       len(c.EpisodeInfo.Query().AllX(ctx)),
			"series_infos":        len(c.SeriesInfo.Query().AllX(ctx)),
			"tv_searches":         len(c.TVSearch.Query().AllX(ctx)),
			"downloads":           len(c.Download.Query().AllX(ctx)),
			"catalog_files":       len(c.CatalogFile.Query().AllX(ctx)),
			"catalog_extra_files": len(c.CatalogExtraFile.Query().AllX(ctx)),
			"subtitles":           len(c.Subtitle.Query().WithMediaFile().AllX(ctx)),
			"user_requests":       len(c.Intent.Query().Where(intent.OriginEQ(intent.OriginUserRequest)).WithScope().WithRequester().AllX(ctx)),
			"request_quota":       len(c.RequestQuota.Query().AllX(ctx)),
			"follows":             len(c.Follow.Query().AllX(ctx)),
		}
		for table, n := range counts {
			if n == 0 {
				t.Errorf("%s: no %s rows", label, table)
			}
		}
		if counts["user_requests"] != wantRequests || counts["subtitles"] != wantSubtitles {
			t.Fatalf("%s: requests=%d subtitles=%d, want %d and %d", label, counts["user_requests"], counts["subtitles"], wantRequests, wantSubtitles)
		}
	}
	read("old before rollout", old, 5, 2)

	next := open()
	dir, err := catalogMigrationDir(dialect.Postgres)
	if err != nil {
		t.Fatal(err)
	}
	addSyntheticMigration(t, dir, "20990101000000_next.sql", `ALTER TABLE intents ADD COLUMN rollout_note text;
ALTER TABLE subtitles ADD COLUMN rollout_score integer;
ALTER TABLE episode_infos ADD COLUMN rollout_flag boolean NOT NULL DEFAULT false;
CREATE TABLE rollout_request_audit (id bigint PRIMARY KEY, request_id bigint NOT NULL REFERENCES intents (id) ON DELETE CASCADE);`)
	if err := migrateCatalogDir(ctx, next.State.DB, dialect.Postgres, "", dir); err != nil {
		t.Fatal(err)
	}

	// The old node reads and writes across the newer schema.
	read("old after expand", old, 5, 2)
	at := populatedAt.Add(96 * time.Hour)
	old.Catalog.Intent.UpdateOneID(600).SetStatus("approved").SetDecidedBy("u-admin").SetDecidedAt(at).ExecX(ctx)
	created := old.Catalog.Intent.Create().SetOrigin(intent.OriginUserRequest).SetRequestedBy("u-req").SetSlotDefinitionID("tv-hd").SetEntityID(102).SetTargetKey("e:102").
		SetIncludeSpecials(true).SetQuotaUnits(1).SetStatus("pending").SaveX(ctx)
	old.Catalog.IntentScope.Create().SetIntentID(created.ID).SetEntityID(102).ExecX(ctx)
	old.Catalog.Subtitle.Create().SetID(522).SetMediaFileID(500).SetOrigin("external").SetLanguage("ja").
		SetFormat("srt").SetMatches([]string{"episode"}).ExecX(ctx)
	old.Catalog.ItemSlot.UpdateOneID(422).SetMonitored(true).ExecX(ctx)

	// The newer node writes its columns beside the old node's rows.
	for _, statement := range []string{
		"UPDATE intents SET rollout_note = 'next' WHERE id = 600",
		"UPDATE subtitles SET rollout_score = 7 WHERE id = 521",
		"UPDATE episode_infos SET rollout_flag = true WHERE id = 200",
		"INSERT INTO rollout_request_audit (id, request_id) VALUES (1, 600)",
	} {
		if _, err := next.State.DB.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	var unset int
	if err := next.State.DB.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM intents WHERE rollout_note IS NULL AND id = $1) +
		(SELECT count(*) FROM subtitles WHERE rollout_score IS NULL AND id = 522) +
		(SELECT count(*) FROM episode_infos WHERE NOT rollout_flag AND id = 201)`, created.ID).Scan(&unset); err != nil || unset != 3 {
		t.Fatalf("old node's rows under the new columns = %d, %v", unset, err)
	}
	read("old after mixed writes", old, 6, 3)
	approved := old.Catalog.Intent.GetX(ctx, 600)
	if approved.Status != "approved" || approved.DecidedBy == nil || *approved.DecidedBy != "u-admin" {
		t.Fatalf("old node's approval = %+v", approved)
	}

	// A restart of this build tolerates the unknown expand migration.
	restarted := open()
	read("restarted", restarted, 6, 3)
}
