package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

var pcdTestOps = []model.PcdAppliedOp{{Path: "ops/1.synthetic.sql", SHA256: strings.Repeat("ab", 32)}}

func pcdCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (f pcdFixture) refresh(t *testing.T, revision int64, commit string, updates ...PcdUpstreamUpdate) PcdRefreshResult {
	t.Helper()
	got, err := f.store.RefreshPcdUpstream(t.Context(), PcdRefresh{
		DatabaseID: f.database, ExpectedPinRevision: revision, TargetCommit: commit, AppliedOps: pcdTestOps, Updates: updates,
	})
	pcdCheck(t, err)
	return got
}

func TestPcdRefreshPinAndRevisions(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		f := openPcd(t, config, merge.StrategyAsk)
		ctx := t.Context()
		initial, err := f.store.ReadPcdPin(ctx, f.database)
		pcdCheck(t, err)
		if initial.Revision != 1 || initial.Commit != "" || initial.AppliedOps != nil {
			t.Fatalf("new pin = %+v", initial)
		}

		local := pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": "30"})
		_, err = f.edit(t, PcdEdit{EntityID: f.delay, ExpectedRevision: 1, Layer: merge.LayerLocal, Candidate: local})
		pcdCheck(t, err)
		upstream := pcdDoc(t, pcdDelay, map[string]string{"name": `"Updated"`, "torrent_delay": "45"})
		update := PcdUpstreamUpdate{EntityID: f.delay, ExpectedRevision: 2, Upstream: upstream}
		first := f.refresh(t, 1, "a", update)
		write := first.Updates[f.delay]
		if first.Pin.Revision != 2 || first.Pin.Commit != "a" || !slices.Equal(first.Pin.AppliedOps, pcdTestOps) ||
			write.Revision != 3 || !write.Changed || write.Effective["torrent_delay"] != pcdValue(t, "30") ||
			write.Effective["name"] != pcdValue(t, `"Updated"`) {
			t.Fatalf("refresh result = %+v", first)
		}
		state := f.load(t, f.delay)
		rows := f.rows(t, f.delay)
		pending := rows["local:torrent_delay"]
		if state.Name != "Updated" || state.Upstream["torrent_delay"] != pcdValue(t, "45") ||
			pending.State != "pending" || pending.PendingUpstream == nil || *pending.PendingUpstream != "45" {
			t.Fatalf("refreshed state = %+v, patches = %+v", state, rows)
		}
		if retry := f.refresh(t, 1, "a", update); !reflect.DeepEqual(retry.Pin, first.Pin) || len(retry.Updates) != 0 {
			t.Fatalf("same-target retry = %+v", retry)
		}
		_, err = f.edit(t, PcdEdit{EntityID: f.delay, ExpectedRevision: 2, Layer: merge.LayerLocal, Candidate: local})
		if !errors.Is(err, ErrPcdStaleRevision) {
			t.Fatalf("pre-refresh edit = %v", err)
		}
		err = f.store.Transact(ctx, func(tx *Tx) error {
			_, err := tx.UpdatePcdUpstream(ctx, f.delay, local)
			return err
		})
		if !errors.Is(err, ErrPcdUnsupported) {
			t.Fatalf("unfenced update of pinned entity = %v", err)
		}

		// Changing only provenance leaves entity and patch revisions alone.
		second := f.refresh(t, 2, "b", PcdUpstreamUpdate{EntityID: f.delay, ExpectedRevision: 3, Upstream: upstream})
		if second.Pin.Revision != 3 || second.Updates[f.delay].Changed ||
			!reflect.DeepEqual(f.load(t, f.delay), state) || !reflect.DeepEqual(f.rows(t, f.delay), rows) {
			t.Fatalf("provenance-only refresh = %+v", second)
		}
		newer := f.refresh(t, 3, "newer", PcdUpstreamUpdate{
			EntityID: f.delay, ExpectedRevision: 3,
			Upstream: pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": "90"}),
		})
		rollback := f.refresh(t, newer.Pin.Revision, "a", PcdUpstreamUpdate{
			EntityID: f.delay, ExpectedRevision: newer.Updates[f.delay].Revision, Upstream: upstream,
		})
		restored := f.load(t, f.delay)
		if rollback.Pin.Revision != 5 || rollback.Pin.Commit != "a" || restored.Revision != 5 ||
			!reflect.DeepEqual(restored.Upstream, state.Upstream) || !reflect.DeepEqual(restored.Patches, state.Patches) {
			t.Fatalf("rolled back pin = %+v, entity = %+v", rollback.Pin, restored)
		}
		// A proposal prepared when "a" previously held must fail even though
		// the commit at the current pin matches its original base commit.
		_, err = f.store.RefreshPcdUpstream(ctx, PcdRefresh{
			DatabaseID: f.database, ExpectedPinRevision: 2, TargetCommit: "c",
		})
		if !errors.Is(err, ErrPcdStalePin) {
			t.Fatalf("refresh prepared before A → B → A = %v", err)
		}
	})
}

func TestPcdRefreshRollsBackEarlierUpdates(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		f := openPcd(t, config, merge.StrategyAsk)
		pin := f.refresh(t, 1, "previous").Pin
		_, err := f.edit(t, PcdEdit{EntityID: f.delay, ExpectedRevision: 1, Layer: merge.LayerLocal,
			Candidate: pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": "30"})})
		pcdCheck(t, err)
		before := f.load(t, f.delay)
		patches := f.rows(t, f.delay)
		refresh := PcdRefresh{DatabaseID: f.database, ExpectedPinRevision: pin.Revision, TargetCommit: "next",
			Updates: []PcdUpstreamUpdate{
				{EntityID: f.delay, ExpectedRevision: before.Revision, Upstream: pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": "90"})},
				{EntityID: f.peer, ExpectedRevision: 2, Upstream: pcdDoc(t, f.profileDoc("UHD"))},
			},
		}
		result, err := f.store.RefreshPcdUpstream(t.Context(), refresh)
		if !errors.Is(err, ErrPcdStaleRevision) || !reflect.DeepEqual(result, PcdRefreshResult{}) {
			t.Fatalf("refresh with stale second entity = %+v, %v", result, err)
		}
		got, err := f.store.ReadPcdPin(t.Context(), f.database)
		pcdCheck(t, err)
		if !reflect.DeepEqual(got, pin) || !reflect.DeepEqual(f.load(t, f.delay), before) ||
			!reflect.DeepEqual(f.rows(t, f.delay), patches) {
			t.Fatalf("failed refresh changed the pin or the first entity: %+v", got)
		}

		refresh.Updates[1].ExpectedRevision = 1
		result, err = f.store.RefreshPcdUpstream(t.Context(), refresh)
		pcdCheck(t, err)
		if result.Pin.Commit != "next" || result.Pin.Revision != 3 || len(result.Pin.AppliedOps) != 0 ||
			!result.Updates[f.delay].Changed || result.Updates[f.peer].Changed {
			t.Fatalf("corrected refresh = %+v", result)
		}
	})
}

func TestPcdRefreshSerializesCompetingPins(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		f := openPcd(t, config, merge.StrategyAsk)
		ctx := t.Context()
		start := make(chan struct{})
		errs := make(chan error, 2)
		for _, target := range []string{"first", "second"} {
			go func() {
				<-start
				_, err := f.store.RefreshPcdUpstream(ctx, PcdRefresh{
					DatabaseID: f.database, ExpectedPinRevision: 1, TargetCommit: target,
				})
				errs <- err
			}()
		}
		close(start)
		a, b := <-errs, <-errs
		if a != nil {
			a, b = b, a
		}
		if a != nil || !errors.Is(b, ErrPcdStalePin) {
			t.Fatalf("competing refresh errors = %v, %v", a, b)
		}
		pin, err := f.store.ReadPcdPin(ctx, f.database)
		pcdCheck(t, err)
		if pin.Revision != 2 || (pin.Commit != "first" && pin.Commit != "second") {
			t.Fatalf("competing refresh pin = %+v", pin)
		}
	})
}

func TestPcdPinMigrationPreservesPopulatedCatalog(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		engine := dialect.SQLite
		var db *sql.DB
		if config.IsPostgres() {
			engine = dialect.Postgres
			opened, closeDB, err := config.OpenPostgresDB(ctx)
			pcdCheck(t, err)
			defer closeDB()
			db = opened
		} else {
			opened, err := storage.Open(ctx, t.TempDir())
			pcdCheck(t, err)
			defer opened.Close()
			db = opened.DB
		}
		dir, err := catalogMigrationDir(engine)
		pcdCheck(t, err)
		files, err := dir.Files()
		pcdCheck(t, err)
		pins := slices.IndexFunc(files, func(file migrate.File) bool { return strings.HasSuffix(file.Name(), "_pcd_pins.sql") })
		if pins <= 0 {
			t.Fatal("missing pin migration or predecessor")
		}
		pcdCheck(t, LintCatalogMigration(files[pins].Name(), files[pins].Bytes(), false))
		pcdCheck(t, migrateCatalogDialect(ctx, db, engine, files[pins-1].Version()))
		for _, statement := range []string{
			`INSERT INTO pcd_databases (id, created_at, updated_at, name, short_name, kind) VALUES (8, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'Fixture', 'fx', 'git')`,
			`INSERT INTO pcd_entities (id, created_at, updated_at, database_id, name, name_fold, kind, upstream_doc, revision) VALUES (9, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 8, 'HDR', 'hdr', 'custom_format', '{"name":"HDR"}', 3)`,
			`INSERT INTO pcd_patches (id, entity_id, layer, path, op, base, value, updated_at) VALUES (10, 9, 'local', 'name', 'set', '"HDR"', '"Personal HDR"', CURRENT_TIMESTAMP)`,
		} {
			_, err := db.ExecContext(ctx, statement)
			pcdCheck(t, err)
		}
		pcdCheck(t, migrateCatalogDialect(ctx, db, engine, ""))
		var count int
		err = db.QueryRowContext(ctx, `SELECT COUNT(*)
			FROM pcd_databases d JOIN pcd_entities e ON d.id = e.database_id JOIN pcd_patches p ON e.id = p.entity_id
			WHERE d.id = 8 AND d.pinned_commit IS NULL AND d.applied_ops IS NULL AND d.pin_revision = 1
				AND e.id = 9 AND e.revision = 3 AND e.upstream_doc = '{"name":"HDR"}'
				AND p.id = 10 AND p.base = '"HDR"' AND p.value = '"Personal HDR"'`).Scan(&count)
		pcdCheck(t, err)
		if count != 1 {
			t.Fatalf("preserved PCD rows = %d", count)
		}
	})
}

func TestPcdPinBackupRoundTrip(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		f := openPcd(t, config, merge.StrategyAsk)
		_, err := f.edit(t, PcdEdit{EntityID: f.delay, ExpectedRevision: 1, Layer: merge.LayerLocal,
			Candidate: pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": "30"})})
		pcdCheck(t, err)
		want := f.refresh(t, 1, "backup-target", PcdUpstreamUpdate{
			EntityID: f.delay, ExpectedRevision: 2, Upstream: pcdDoc(t, pcdDelay, map[string]string{"torrent_delay": "45"}),
		}).Pin
		wantState := f.load(t, f.delay)
		check := func(t *testing.T, restored *Store) {
			t.Helper()
			pin, err := restored.ReadPcdPin(t.Context(), f.database)
			pcdCheck(t, err)
			state, err := restored.ReadPcdEntity(t.Context(), f.delay)
			pcdCheck(t, err)
			if !reflect.DeepEqual(pin, want) || !reflect.DeepEqual(state, wantState) {
				t.Fatalf("restored pin = %+v, entity = %+v", pin, state)
			}
		}
		version, err := backup.CurrentSchemaVersion(ctx, f.store.State.DB)
		pcdCheck(t, err)
		now := time.Now()
		meta := backup.Meta{AppVersion: "test", Node: "test", SchemaVersion: version, CreatedAt: now}
		t.Run("logical", func(t *testing.T) {
			targetConfig := DatabaseConfig{}
			engine := backup.DialectSQLite
			if config.IsPostgres() {
				targetConfig = PostgreSQL(storetest.PostgresDSN(t))
				engine = backup.DialectPostgres
			}
			options := backup.LogicalOptions{Meta: meta, Dialect: engine}
			archive := filepath.Join(t.TempDir(), "logical.tar.zst")
			_, err := backup.ExportLogical(t.Context(), f.store.State.DB, archive, options)
			pcdCheck(t, err)
			file, err := os.Open(archive)
			pcdCheck(t, err)
			defer file.Close()
			target := openConformanceStoreConfig(t, t.Context(), t.TempDir(), nil, targetConfig)
			_, _, err = backup.ImportLogical(t.Context(), target.State.DB, file, options)
			pcdCheck(t, err)
			check(t, target)
		})
		if !config.IsPostgres() {
			t.Run("physical", func(t *testing.T) {
				archive := filepath.Join(t.TempDir(), "physical.tar.zst")
				pcdCheck(t, backup.CreatePhysicalSQLite(t.Context(), f.store.State.DB, archive, meta))
				versions, err := SchemaVersions()
				pcdCheck(t, err)
				stateDir := t.TempDir()
				_, err = backup.StageRestore(t.Context(), backup.StageOptions{StateDir: stateDir, Archive: archive, SchemaVersions: versions})
				pcdCheck(t, err)
				_, err = backup.ApplyPendingRestore(t.Context(), stateDir, now)
				pcdCheck(t, err)
				check(t, openConformanceStore(t, t.Context(), stateDir, nil))
			})
		}
	})
}
