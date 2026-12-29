package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func TestPlatformChangeLogResumeAndLag(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		config := rootFolderTestConfig(t, false)
		config.Database, config.NodeID = database, "events-a"
		node := openTestApp(t, config)
		publish := func(kind string) {
			t.Helper()
			if err := node.store.Transact(ctx, func(tx *store.Tx) error {
				return tx.Publish(ctx, "jobs", "resource.changed", map[string]string{"resource": kind})
			}); err != nil {
				t.Fatal(err)
			}
		}
		start, reset, err := node.EventStart(ctx, "")
		if err != nil || reset {
			t.Fatalf("start = %q, %v, %v", start, reset, err)
		}
		publish("download")
		publish("item")
		var events []eventCheck
		deadline := time.Now().Add(30 * time.Second)
		for len(events) < 2 && time.Now().Before(deadline) {
			got, err := node.EventsAfterCursor(ctx, start, 10)
			if err != nil {
				t.Fatal(err)
			}
			events = events[:0]
			for _, event := range got {
				events = append(events, eventCheck{event.Cursor, event.Permission})
			}
			time.Sleep(20 * time.Millisecond)
		}
		if len(events) != 2 || events[0].permission != "activity:read" || events[1].permission != "library:read" {
			t.Fatalf("events = %+v", events)
		}
		// Resuming from the first change continues after it on any node.
		resumed, reset, err := node.EventStart(ctx, events[0].cursor)
		if err != nil || reset || resumed != events[0].cursor {
			t.Fatalf("resume = %q, %v, %v", resumed, reset, err)
		}
		// A cursor ahead of the log, or not from this log, resets.
		for _, unknown := range []string{"99999999", "9000000000000000000000000001"} {
			if _, reset, err := node.EventStart(ctx, unknown); err != nil || !reset {
				t.Fatalf("resume %q: reset = %v, %v", unknown, reset, err)
			}
		}
		if !database.IsPostgres() {
			if issues, err := (health.EventLogLagCheck{Read: node.store.ChangeLogLag, Limit: time.Millisecond}).Run(ctx); err != nil || len(issues) != 0 {
				t.Fatalf("SQLite lag issues = %+v, %v", issues, err)
			}
			return
		}
		// An open writer holds back a later commit; the lag check reports it.
		open, err := node.store.State.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer open.Rollback()
		if _, err := open.ExecContext(ctx, "SELECT pg_current_xact_id()"); err != nil {
			t.Fatal(err)
		}
		publish("download")
		time.Sleep(50 * time.Millisecond)
		check := health.EventLogLagCheck{Read: node.store.ChangeLogLag, Limit: 10 * time.Millisecond}
		issues, err := check.Run(ctx)
		if err != nil || len(issues) != 1 || issues[0].Code != "platform.event_log_lag" {
			t.Fatalf("lag issues = %+v, %v", issues, err)
		}
		if err := open.Rollback(); err != nil {
			t.Fatal(err)
		}
		deadline = time.Now().Add(30 * time.Second)
		for {
			issues, err = check.Run(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(issues) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("lag did not clear: %+v", issues)
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
}

type eventCheck struct{ cursor, permission string }

// TestPlatformReadinessAndEphemeralProgress checks readiness (ARC-031,
// PLT-095, PLT-026 step 1) and that ephemeral download progress reaches
// streams with its audience permission (PLT-071).
func TestPlatformReadinessAndEphemeralProgress(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		if !database.IsPostgres() {
			checkReadinessAndProgress(t, database, nil)
			return
		}
		for _, role := range []string{node.RoleAPI, node.RoleWorker} {
			t.Run(role, func(t *testing.T) {
				checkReadinessAndProgress(t, database, []string{role})
			})
		}
	})
}

func checkReadinessAndProgress(t *testing.T, database store.DatabaseConfig, roles []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	config := rootFolderTestConfig(t, false)
	config.Database, config.NodeID, config.Roles = database, "ready-a", roles
	app := openTestApp(t, config)
	if err := app.Ready(ctx); err != nil {
		t.Fatalf("ready before Start: %v", err)
	}
	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if !stopped {
			stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = app.Stop(stop)
		}
	}()
	// On PostgreSQL both roles become ready when their LISTEN session subscribes.
	waitUntil(t, ctx, func() bool { return app.Ready(ctx) == nil })
	if database.IsPostgres() != app.store.ListenerSubscribed() {
		t.Fatalf("ready with listener subscribed = %v", app.store.ListenerSubscribed())
	}
	if worker := len(roles) == 0 || roles[0] == node.RoleWorker; app.scheduler.Started() != worker {
		t.Fatalf("scheduler started = %v for roles %v", app.scheduler.Started(), roles)
	}

	writer := app.store
	if database.IsPostgres() {
		writer = openPlatformPeer(t, ctx, config.StateDir, database)
	}
	events, stop := app.SubscribeEphemeral()
	defer stop()
	if err := writer.PublishEphemeral(ctx, "activity", store.DownloadProgressKind, map[string]any{
		"type": store.DownloadProgressKind, "resource": "download", "id": "d1", "progress": 0.5,
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case event := <-events:
		if event.Type != store.DownloadProgressKind || event.Topic != "activity" || event.Permission != "activity:read" || event.Cursor != "" {
			t.Fatalf("event = %+v", event)
		}
	case <-ctx.Done():
		t.Fatal("no ephemeral event")
	}

	app.Drain()
	if err := app.Ready(ctx); !errors.Is(err, errDraining) {
		t.Fatalf("draining node ready: %v", err)
	}
	if err := app.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	stopped = true
	if app.store.ListenerSubscribed() || app.tailer.Started() || app.scheduler.Started() {
		t.Fatal("Stop returned with a running event listener, tailer or scheduler")
	}
	select {
	case <-app.observability.health.Done():
	default:
		t.Fatal("Stop returned with a running health trigger watcher")
	}
}
