//go:build darwin || linux

package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/blackhole"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blackholestate"
)

func fixtureBlackholeRoot(t *testing.T) blackholeRoot {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	bhCheck(t, err)
	info, err := os.Stat(path)
	bhCheck(t, err)
	st := info.Sys().(*syscall.Stat_t)
	return blackholeRoot{path, blackhole.FileID{Device: uint64(st.Dev), Inode: uint64(st.Ino)}}
}

func TestBlackholeWorkerProtocol(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg store.DatabaseConfig) {
		ctx := t.Context()
		dir := t.TempDir()
		open := func() *store.Store {
			db, err := store.OpenConfigured(ctx, dir, cfg, store.BackupOptions{})
			bhCheck(t, err)
			workers := river.NewWorkers()
			river.AddWorker(workers, &blackholeTestWorker{})
			bhCheck(t, db.ConfigureQueue(workers))
			return db
		}
		db := open()
		defer func() { db.Close() }()
		owner := blackholeOwner{uuid.New(), uuid.New()}
		config := blackholeConfig{owner, fixtureBlackholeRoot(t), fixtureBlackholeRoot(t)}
		_, err := db.Queue.Insert(ctx, blackholeTestJob{}, nil)
		bhCheck(t, err)
		job := claimBlackholeJob(t, ctx, db)
		binding := func() localBlackholeStore {
			id := uuid.New()
			bhCheck(t, db.Catalog.Download.Create().SetID(id.String()).SetReleaseTitle("fixture").SetReleaseID(id.String()).SetNzbURL("fixture").Exec(ctx))
			f, err := db.Claim(ctx, "download:"+id.String(), job.JobRow)
			bhCheck(t, err)
			return localBlackholeStore{db: db, id: id, fence: f, attempt: job.JobRow}
		}
		b := binding()
		openWorker := func() *blackholeWorker {
			b.db = db
			w, err := newBlackholeWorker(ctx, b, owner, config)
			bhCheck(t, err)
			return w
		}
		w := openWorker()
		wrong := owner
		wrong.node = uuid.New()
		if _, err := newBlackholeWorker(ctx, b, wrong, config); err == nil {
			t.Fatal("foreign node constructed worker")
		}
		data := []byte("original")
		bhCheck(t, w.submit(ctx, data, blackhole.Torrent, time.Minute))
		if err := w.submit(ctx, data, blackhole.Torrent, time.Minute); !ent.IsConstraintError(err) {
			t.Fatal("repeated submit", err)
		}
		ref := filepath.Join(config.watch.path, b.id.String()+".torrent")
		published, err := os.ReadFile(ref)
		bhCheck(t, err)
		if string(published) != string(data) {
			t.Fatal("wrong bytes")
		}
		foreign := config
		foreign.owner.namespace = uuid.New()
		if _, err := newBlackholeWorker(ctx, b, foreign.owner, foreign); err == nil {
			t.Fatal("foreign namespace took over intent")
		}
		entry := b.id.String()
		entryDir := filepath.Join(config.completed.path, entry)
		bhCheck(t, os.Mkdir(entryDir, 0700))
		payload := filepath.Join(entryDir, "episode.mkv")
		bhCheck(t, os.WriteFile(payload, []byte("finished"), 0600))
		_, err = db.State.DB.ExecContext(ctx, `CREATE TABLE fixture_handoffs(download_id TEXT PRIMARY KEY, entry TEXT NOT NULL, revision BIGINT NOT NULL)`)
		bhCheck(t, err)
		calls := 0
		sink := func(ctx context.Context, tx *store.Tx, h blackholeHandoff) error {
			row, err := tx.Catalog.BlackholeState.Query().Where(blackholestate.DownloadID(b.id.String())).Only(ctx)
			if err != nil {
				return err
			}
			if row.Revision != h.Revision || row.Baseline.Last.Sub(row.Baseline.Since) < time.Minute || h.Entry != entry || h.Completed != config.completed.pin || h.Download != b.id || h.Namespace != row.NamespaceID {
				return errors.New("handoff lacks committed evidence")
			}
			calls++
			_, err = tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), `INSERT INTO fixture_handoffs (download_id,entry,revision) VALUES (?,?,?) ON CONFLICT(download_id) DO UPDATE SET revision=excluded.revision,entry=excluded.entry`), h.Download.String(), h.Entry, h.Revision)
			return err
		}
		start := time.Now().UTC()
		poll := func(seconds int, expectedCalls int, bad bool) {
			t.Helper()
			w.now = func() time.Time { return start.Add(time.Duration(seconds) * time.Second) }
			err := w.poll(ctx, sink)
			if (err != nil) != bad || calls != expectedCalls {
				t.Fatal(seconds, calls, err)
			}
		}
		poll(0, 0, false)
		bhCheck(t, db.Close())
		db = open()
		w = openWorker()
		poll(59, 0, false)
		poll(10, 0, false) // clock rollback through restart
		poll(70, 0, false)
		// Replace a configured path beneath a running worker. Construction
		// must also refuse it, and the prior valid interval must be lost.
		held := filepath.Join(t.TempDir(), "original")
		bhCheck(t, os.Rename(config.completed.path, held))
		bhCheck(t, os.Mkdir(config.completed.path, 0700))
		poll(130, 0, true)
		if _, err := newBlackholeWorker(ctx, b, owner, config); err == nil {
			t.Fatal("accepted replaced root")
		}
		bhCheck(t, os.Rename(config.completed.path, filepath.Join(t.TempDir(), "replacement")))
		bhCheck(t, os.Rename(held, config.completed.path))
		poll(131, 0, false)
		// A failing handoff transaction rolls back only its request. The
		// observation is already durable and a later poll can deliver it.
		w.now = func() time.Time { return start.Add(191 * time.Second) }
		rejected := errors.New("fixture import queue unavailable")
		err = w.poll(ctx, func(ctx context.Context, tx *store.Tx, h blackholeHandoff) error {
			_, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), "INSERT INTO fixture_handoffs VALUES (?,?,?)"), h.Download.String(), h.Entry, h.Revision)
			return errors.Join(err, rejected)
		})
		if !errors.Is(err, rejected) {
			t.Fatal(err)
		}
		evidence, _, err := w.store.load(ctx)
		bhCheck(t, err)
		if !evidence.Baseline.Last.Equal(w.now()) {
			t.Fatal(evidence.Baseline)
		}
		var pending int
		bhCheck(t, db.State.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM fixture_handoffs").Scan(&pending))
		if pending != 0 {
			t.Fatal("rolled-back handoff persisted")
		}
		// Split the same two stages used by poll so each mutation happens
		// after the readiness evidence commits and before the sink can run.
		observeReady := func() int64 {
			t.Helper()
			roots, err := config.open()
			bhCheck(t, err)
			defer closeBlackholeRoots(roots)
			observed, revision, err := w.store.observeAt(ctx, roots, w.now())
			bhCheck(t, err)
			if observed != entry {
				t.Fatal("expected settled entry", observed)
			}
			return revision
		}
		seconds := 192
		for _, tc := range []struct {
			name   string
			mutate func() func()
		}{
			{"same-size nested file replacement", func() func() {
				held := filepath.Join(t.TempDir(), "episode.mkv")
				bhCheck(t, os.Rename(payload, held))
				bhCheck(t, os.WriteFile(payload, []byte("replaced"), 0600))
				return func() { bhCheck(t, os.Rename(held, payload)) }
			}},
			{"missing UUID", func() func() {
				held := filepath.Join(config.completed.path, "unmatched")
				bhCheck(t, os.Rename(entryDir, held))
				return func() { bhCheck(t, os.Rename(held, entryDir)) }
			}},
			{"ambiguous UUID", func() func() {
				duplicate := entryDir + ".mkv"
				bhCheck(t, os.WriteFile(duplicate, []byte("duplicate"), 0600))
				return func() { bhCheck(t, os.Remove(duplicate)) }
			}},
			{"unsafe child", func() func() {
				link := filepath.Join(entryDir, "link.mkv")
				bhCheck(t, os.Symlink(ref, link))
				return func() { bhCheck(t, os.Remove(link)) }
			}},
			{"completed root replacement", func() func() {
				held := filepath.Join(t.TempDir(), "completed")
				bhCheck(t, os.Rename(config.completed.path, held))
				bhCheck(t, os.Mkdir(config.completed.path, 0700))
				return func() {
					bhCheck(t, os.Remove(config.completed.path))
					bhCheck(t, os.Rename(held, config.completed.path))
				}
			}},
		} {
			t.Log(tc.name)
			w.now = func() time.Time { return start.Add(time.Duration(seconds) * time.Second) }
			revision := observeReady()
			restore := tc.mutate()
			seconds++
			if err := w.handoff(ctx, entry, revision, sink); err == nil || calls != 0 {
				t.Fatal("invalid payload reached the sink", calls, err)
			}
			state, resetRev, err := w.store.load(ctx)
			bhCheck(t, err)
			if resetRev != revision+1 || state.Baseline != (blackhole.Baseline{Last: w.now()}) {
				t.Fatal("settle reset was not committed", resetRev, state.Baseline)
			}
			if err := w.handoff(ctx, entry, revision, sink); !errors.Is(err, store.ErrStaleClaim) || calls != 0 {
				t.Fatal("superseded revision reached the sink", calls, err)
			}
			restore()
			poll(seconds, 0, false)
			poll(seconds+59, 0, false)
			seconds += 60
		}
		poll(seconds, 1, false)
		poll(seconds+1, 2, false)
		var n int
		bhCheck(t, db.State.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM fixture_handoffs").Scan(&n))
		if n != 1 {
			t.Fatal(n)
		}
		revision := observeReady()
		_, err = db.Claim(ctx, b.fence.Subject, job.JobRow)
		bhCheck(t, err)
		if err := w.handoff(ctx, entry, revision, sink); !errors.Is(err, store.ErrStaleClaim) || calls != 2 {
			t.Fatal("superseded claim reached the sink", calls, err)
		}
		if err := w.poll(ctx, sink); !errors.Is(err, store.ErrStaleClaim) || calls != 2 {
			t.Fatal(calls, err)
		}
		parent, err := db.Catalog.Download.Get(ctx, b.id.String())
		bhCheck(t, err)
		got, err := os.ReadFile(payload)
		bhCheck(t, err)
		if parent.Retention != "none" || parent.Removal != nil || parent.DataDeleted || string(got) != "finished" {
			t.Fatal(parent, string(got))
		}

		// Stop between the committed intent and its phase update, on each
		// side of filesystem publication. Restart only reconciles the receipt.
		for _, receipt := range []bool{false, true} {
			b = binding()
			w = openWorker()
			roots, err := config.open()
			bhCheck(t, err)
			if receipt {
				_, err = blackhole.Submit(ctx, w.store, roots, b.id, data, time.Minute)
				bhCheck(t, err)
				bhCheck(t, roots.Watch.Remove(b.id.String()+".torrent")) // simulated watcher
			} else {
				crash := afterBlackholeIntent{w.store, func() error { return errBlackholeCrash }}
				_, err = blackhole.Submit(ctx, crash, roots, b.id, data, time.Minute)
				if !errors.Is(err, errBlackholeCrash) {
					t.Fatal(err)
				}
			}
			closeBlackholeRoots(roots)
			bhCheck(t, db.Close())
			db = open()
			w = openWorker()
			err = w.poll(ctx, sink)
			if (receipt && err != nil) || (!receipt && !errors.Is(err, blackhole.ErrIndeterminate)) {
				t.Fatal(receipt, err)
			}
			state, _, err := w.store.load(ctx)
			bhCheck(t, err)
			want := blackhole.Indeterminate
			if receipt {
				want = blackhole.Published
			}
			if state.Phase != want || state.Baseline != (blackhole.Baseline{}) || calls != 2 {
				t.Fatal(receipt, state, calls)
			}
			if err := w.submit(ctx, data, blackhole.Torrent, time.Minute); !ent.IsConstraintError(err) {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(config.watch.path, b.id.String()+".torrent")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("resubmitted", err)
			}
		}

		// A claim superseded after intent commit must never write the spool.
		b = binding()
		w = openWorker()
		roots, err := config.open()
		bhCheck(t, err)
		defer closeBlackholeRoots(roots)
		stale := afterBlackholeIntent{w.store, func() error {
			_, err := db.Claim(ctx, b.fence.Subject, job.JobRow)
			return err
		}}
		_, err = blackhole.Submit(ctx, stale, roots, b.id, data, time.Minute)
		if !errors.Is(err, store.ErrStaleClaim) || !errors.Is(err, blackhole.ErrIndeterminate) {
			t.Fatal("publication escaped a stale fence", err)
		}
		if _, err := roots.Watch.Lstat(b.id.String() + ".torrent"); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("stale worker wrote the spool", err)
		}
	})
}

var errBlackholeCrash = errors.New("simulated interruption after intent commit")

type afterBlackholeIntent struct {
	localBlackholeStore
	after func() error
}

func (s afterBlackholeIntent) InsertIntent(ctx context.Context, r blackhole.Record) error {
	if err := s.localBlackholeStore.InsertIntent(ctx, r); err != nil {
		return err
	}
	return s.after()
}
