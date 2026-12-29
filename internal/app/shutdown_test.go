package app

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/lease"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	entschedule "github.com/gpdl49/bonnyread/internal/platform/store/ent/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

const (
	tvShutdownMode   = "BONNYREAD_TEST_TV_SHUTDOWN_MODE"
	tvShutdownDSN    = "BONNYREAD_TEST_TV_SHUTDOWN_DSN"
	tvShutdownDrain  = 600 * time.Millisecond
	tvShutdownGrace  = 2 * time.Second
	tvShutdownBudget = tvShutdownDrain + tvShutdownGrace + 2750*time.Millisecond
)

type shutdownPlacement struct {
	mediaRoots
	dir, mode string
}

func (p shutdownPlacement) Commit(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
	result, err := p.mediaRoots.Commit(ctx, effect)
	if err != nil {
		return result, err
	}
	if err := os.WriteFile(filepath.Join(p.dir, "published"), []byte(effect.Destination), 0600); err != nil {
		return result, err
	}
	if p.mode == "ignores-context" {
		select {}
	}
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := os.WriteFile(filepath.Join(p.dir, "cancelled"), nil, 0600); err != nil {
				return result, err
			}
			return result, ctx.Err()
		case <-poll.C:
			if _, err := os.Stat(filepath.Join(p.dir, "finish")); err == nil {
				return result, nil
			} else if !errors.Is(err, fs.ErrNotExist) {
				return result, err
			}
		}
	}
}

const shutdownFixtureKey = "node:shutdown-test"

func seedShutdownNode(ctx context.Context, core *App) error {
	manager := &lease.Manager{DB: core.store.State.DB, Node: core.nodeID, TTL: time.Minute}
	if _, acquired, err := manager.Acquire(ctx, shutdownFixtureKey); err != nil {
		return err
	} else if !acquired {
		return errors.New("could not acquire fixture lease")
	}
	return core.scheduler.EnsureSystem(ctx, schedule.Def{
		Key: shutdownFixtureKey, Kind: tvImportRecoveryArgs{}.Kind(), SpecKind: schedule.Interval,
		Spec: "1h", NodeID: core.nodeID,
	})
}

// The test process can enqueue probes while it still holds SQLite's flock.
// Use a transaction to insert shared and node-affine work at the same time.
func tvShutdownHandler(core *App, api http.Handler) http.Handler {
	if os.Getenv(tvShutdownMode) == "" {
		return api
	}
	mux := http.NewServeMux()
	mux.Handle("/", api)
	mux.HandleFunc("POST /test-pending", func(w http.ResponseWriter, r *http.Request) {
		err := core.store.Transact(r.Context(), func(tx *store.Tx) error {
			for _, queue := range []string{river.QueueDefault, store.IOQueue, node.NodeQueue(core.nodeID)} {
				opts := &river.InsertOpts{Queue: queue}
				if _, err := core.store.Queue.InsertTx(r.Context(), tx.SQL, workArgs{Action: "shutdown-probe"}, opts); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	return mux
}

func TestSIGTERMDrainsTVImport(t *testing.T) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			for _, mode := range []string{"finishes", "expires", "killed-during-grace", "ignores-context"} {
				t.Run(mode, func(t *testing.T) {
					var dsn string
					if backend == "postgres" {
						dsn = storetest.PostgresDSN(t)
					}
					h := newTVRestartFixture(t, true)
					h.dsn = dsn
					h.config.Database, h.config.NodeID = store.PostgreSQL(dsn), "shutdown-test"
					// Keep the source so checkJobs can distinguish a duplicate
					// submission from NZBFast's normal completed-data removal.
					h.config.NZBFastKeepCompleted = true
					h.shutdownMode = mode
					h.writeConfig()
					h.grab(false)
					h.checkShutdownImport(mode)
				})
			}
		})
	}
}

func (h *tvRestart) checkShutdownImport(mode string) {
	h.Helper()
	var relative string
	waitUntil(h.T, h.ctx, func() bool {
		path, err := os.ReadFile(filepath.Join(h.root, "published"))
		relative = string(path)
		return err == nil
	})
	destination := filepath.Join(h.config.TVLibraryDir, relative)
	published, err := os.Stat(destination)
	h.must(err)
	started := time.Now()
	h.must(h.process.Process.Signal(syscall.SIGTERM))
	waitUntil(h.T, h.ctx, func() bool {
		request, err := http.NewRequestWithContext(h.ctx, http.MethodGet, h.origin+"/readyz", nil)
		h.must(err)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			h.Fatalf("listener closed before readiness drained: %v", err)
		}
		response.Body.Close()
		return response.StatusCode == http.StatusServiceUnavailable
	})
	h.call(http.MethodPost, "/test-pending", "", http.StatusOK)

	switch mode {
	case "finishes":
		h.must(os.WriteFile(filepath.Join(h.root, "finish"), nil, 0600))
		h.must(h.process.Wait())
	case "killed-during-grace":
		h.must(h.process.Process.Signal(syscall.SIGKILL))
		h.waitKilled()
	default:
		h.must(h.process.Wait())
	}
	elapsed := time.Since(started)
	if elapsed >= tvShutdownBudget {
		h.Errorf("process exited after %s, budget %s", elapsed, tvShutdownBudget)
	}
	if mode == "expires" {
		cancelled, err := os.Stat(filepath.Join(h.root, "cancelled"))
		h.must(err)
		if cancelled.ModTime().Sub(started) < tvShutdownDrain+tvShutdownGrace-100*time.Millisecond {
			h.Error("running import was cancelled before the grace expired")
		}
	}

	wantAttempts := 1
	h.inspectStore(func(db *store.Store) {
		cleanNode := mode != "killed-during-grace"
		h.checkShutdownProbes(db, cleanNode)
		h.checkShutdownNode(db, cleanNode)
		if mode == "finishes" {
			return
		}
		row := db.Catalog.Download.Query().OnlyX(h.ctx)
		if row.Phase != download.PhaseImporting || row.LibraryPath != relative {
			h.Fatalf("interrupted import = %s at %q", row.Phase, row.LibraryPath)
		}
		h.wantUnrecorded(db.Catalog)
		h.checkLibrary(relative)
		for _, job := range h.jobs(db) {
			if job.action != tvImportAction {
				continue
			}
			if job.State == rivertype.JobStateRunning {
				if mode == "expires" {
					h.Fatal("cooperative worker did not return its attempt to River")
				}
				// Age the persisted attempt so River's real rescuer can run
				// without waiting out the import worker's production timeout.
				_, err := db.State.DB.ExecContext(h.ctx, store.Bind(db.IsPostgres(),
					"UPDATE river_job SET attempted_at = ? WHERE id = ?"), time.Now().UTC().Add(-24*time.Hour), job.ID)
				h.must(err)
				wantAttempts = 2
			} else if mode != "expires" || job.State != rivertype.JobStateAvailable || job.Attempt != 0 {
				h.Fatalf("interrupted River attempt = %s, attempt %d", job.State, job.Attempt)
			}
		}
	})
	if mode != "finishes" {
		h.shutdownMode = ""
		h.launch(false)
		h.waitPhase(download.PhaseImported)
		h.shutdown()
	}
	h.checkImported(&relative)
	h.checkJobs(map[string]int{tvSubmitAction: 1, tvImportAction: wantAttempts})
	after, err := os.Stat(destination)
	h.must(err)
	if !os.SameFile(published, after) || !published.ModTime().Equal(after.ModTime()) {
		h.Error("recovery rewrote the published file")
	}
}

func (h *tvRestart) checkShutdownProbes(db *store.Store, clean bool) {
	h.Helper()
	params := river.NewJobListParams().Queues(river.QueueDefault, store.IOQueue, node.NodeQueue(h.config.NodeID)).
		Where("args ->> 'action' = 'shutdown-probe'")
	result, err := db.Queue.JobList(h.ctx, params)
	h.must(err)
	if len(result.Jobs) != 3 {
		h.Fatalf("found %d shutdown probes, want three", len(result.Jobs))
	}
	for _, job := range result.Jobs {
		want := rivertype.JobStateAvailable
		if clean && job.Queue == node.NodeQueue(h.config.NodeID) {
			want = rivertype.JobStateCancelled
		}
		if job.Attempt != 0 || job.State != want {
			h.Errorf("probe queue %s: attempt %d, state %s (want %s)", job.Queue, job.Attempt, job.State, want)
		}
	}
}

func (h *tvRestart) checkShutdownNode(db *store.Store, stopped bool) {
	h.Helper()
	var stoppedAt int64
	h.must(db.State.DB.QueryRowContext(h.ctx, store.Bind(db.IsPostgres(),
		"SELECT stopped_at_ms FROM nodes WHERE id = ?"), h.config.NodeID).Scan(&stoppedAt))
	if (stoppedAt > 0) != stopped {
		h.Errorf("node stopped_at_ms = %d, want stopped=%t", stoppedAt, stopped)
	}
	if hasSchedule := db.Catalog.Schedule.Query().Where(entschedule.IDEQ(shutdownFixtureKey)).ExistX(h.ctx); hasSchedule == stopped {
		h.Errorf("node schedule exists=%t, want %t", hasSchedule, !stopped)
	}
	if !stopped {
		return
	}
	manager := &lease.Manager{DB: db.State.DB}
	if holder, live, err := manager.Holder(h.ctx, shutdownFixtureKey); err != nil || live || holder != "" {
		h.Errorf("lease was not released on shutdown: %q, %t, %v", holder, live, err)
	}
}
