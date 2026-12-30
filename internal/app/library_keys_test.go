package app

import (
	"context"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func isSnooze(err error) bool {
	var snooze *river.JobSnoozeError
	return errors.As(err, &snooze)
}

// TestPlatformLibraryKeys runs library job attempts on two nodes of one
// database. One title key admits one attempt at a time, and the waiting
// attempt snoozes rather than failing. A completion is fenced by the key, and
// the per-root limit holds across nodes. Extraction stays at one per node
// (PLT-033, IMP-093, IMP-094, DLD-072).
func TestPlatformLibraryKeys(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		dir := t.TempDir()
		one := &App{store: openPlatformStore(t, ctx, dir, config), nodeID: "a"}
		two := &App{store: openPlatformPeer(t, ctx, dir, config), nodeID: "b"}
		var nextID int64
		attemptOn := func(node *App, action string) *attempt {
			nextID++
			now := time.Now()
			return &attempt{app: node, job: &river.Job[workflow.Args]{
				JobRow: &rivertype.JobRow{ID: nextID, Attempt: 1, AttemptedAt: &now},
				Args:   workflow.Args{Action: action},
			}}
		}
		committed := func(work *attempt) error {
			return work.app.store.Transact(ctx, func(tx *store.Tx) error { return work.checkKeys(ctx, tx) })
		}

		// One node imports the title; the other's attempt snoozes.
		first, second := attemptOn(one, "import"), attemptOn(two, workflow.TVImportAction)
		firstCtx, err := first.holdTitle(ctx, 42)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := second.holdTitle(ctx, 42); !isSnooze(err) {
			t.Fatalf("second node's attempt on a busy title = %v, want a snooze", err)
		}
		if err := committed(first); err != nil {
			t.Fatalf("holder's completion check: %v", err)
		}
		// Another title is independent.
		other := attemptOn(two, "import")
		if _, err := other.holdTitle(ctx, 43); err != nil {
			t.Fatalf("other title: %v", err)
		}

		// Three imports on two nodes share one root: two hold slots.
		rootRelease, err := first.holdRoot(firstCtx, "movies")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := other.holdRoot(ctx, "movies"); err != nil {
			t.Fatal(err)
		}
		third := attemptOn(one, "import")
		if _, err := third.holdTitle(ctx, 44); err != nil {
			t.Fatal(err)
		}
		saved := rootSlotWait
		rootSlotWait = 100 * time.Millisecond
		defer func() { rootSlotWait = saved }()
		if _, err := third.holdRoot(ctx, "movies"); !isSnooze(err) {
			t.Fatalf("third root slot = %v, want a snooze", err)
		}
		rootRelease()
		if release, err := third.holdRoot(ctx, "movies"); err != nil {
			t.Fatalf("root slot after release: %v", err)
		} else {
			release()
		}

		// The first attempt stops renewing; after its title slot expires the
		// other node takes it, and the stale attempt can no longer commit.
		if _, err := one.store.State.DB.ExecContext(ctx, store.Bind(config.IsPostgres(),
			"UPDATE concurrency_slots SET lock_until_ms = 0 WHERE id = ?"), jobkey.Title(42)+"#0"); err != nil {
			t.Fatal(err)
		}
		if _, err := second.holdTitle(ctx, 42); err != nil {
			t.Fatalf("takeover after expiry: %v", err)
		}
		if err := committed(first); !errors.Is(err, jobkey.ErrLost) {
			t.Fatalf("stale holder's completion check = %v, want ErrLost", err)
		}
		first.releaseKeys(ctx)
		if err := committed(second); err != nil {
			t.Fatalf("new holder after the stale release: %v", err)
		}
		second.releaseKeys(ctx)
		if _, err := attemptOn(one, "import").holdTitle(ctx, 42); err != nil {
			t.Fatalf("title after release: %v", err)
		}

		// Extraction: one per node, independent across nodes.
		extractOne := attemptOn(one, downloads.ExtractAction)
		if _, err := extractOne.holdLibraryKey(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := attemptOn(one, downloads.ExtractAction).holdLibraryKey(ctx); !isSnooze(err) {
			t.Fatalf("second extraction on one node = %v, want a snooze", err)
		}
		if _, err := attemptOn(two, downloads.ExtractAction).holdLibraryKey(ctx); err != nil {
			t.Fatalf("extraction on the other node: %v", err)
		}
	})
}

// TestLibraryActionsUseIOQueue checks IMP-093's queue placement.
func TestLibraryActionsUseIOQueue(t *testing.T) {
	for _, action := range []string{
		"import", workflow.TVImportAction, workflow.ReleaseSourceAction, workflow.TVReleaseSourceAction,
		importing.RetireCleanAction, importing.WriteMetadataAction, importing.TVWriteMetadataAction, "reindex",
	} {
		if got := workQueue(workflow.Args{Action: action}); got != workflow.IOQueue {
			t.Errorf("%s runs in %q, want %q", action, got, workflow.IOQueue)
		}
	}
	if got := (tv.PackImportArgs{}).InsertOpts().Queue; got != workflow.IOQueue {
		t.Errorf("tv_pack_import runs in %q, want %q", got, workflow.IOQueue)
	}
	for _, action := range []string{workflow.TVSubmitAction, workflow.TVObserveAction} {
		if got := workQueue(workflow.Args{Action: action}); got != workflow.TVQueue {
			t.Errorf("%s runs in %q, want %q", action, got, workflow.TVQueue)
		}
	}
}
