package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func TestChangeAudienceRules(t *testing.T) {
	for _, tc := range []struct {
		kind, data, permission, mediaKind string
	}{
		{"resource.changed", `{"resource":"download"}`, "activity:read", "movie"},
		{"resource.changed", `{"resource":"tv_download"}`, "activity:read", "tv"},
		{"resource.changed", `{"resource":"item"}`, "library:read", "movie"},
		{downloadProgressKind, `{"resource":"download"}`, "activity:read", "movie"},
		{"library.scan_completed", `{}`, "library:read", "movie"},
		{"resource.changed", `{"resource":"other"}`, "", ""},
		{"job", `{}`, "", ""},
	} {
		got := changeAudience("topic", tc.kind, json.RawMessage(tc.data))
		if tc.permission == "" {
			if got != nil {
				t.Fatalf("%s %s audience = %+v", tc.kind, tc.data, got)
			}
			continue
		}
		if got == nil || got.Permission != tc.permission || got.Kind != tc.mediaKind {
			t.Fatalf("%s %s audience = %+v", tc.kind, tc.data, got)
		}
	}
}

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
			if issues, err := (eventLogLagCheck{app: node, limit: time.Millisecond}).Run(ctx); err != nil || len(issues) != 0 {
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
		check := eventLogLagCheck{app: node, limit: 10 * time.Millisecond}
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
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		config := rootFolderTestConfig(t, false)
		config.Database, config.NodeID = database, "ready-a"
		node := openTestApp(t, config)
		if err := node.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer func() {
			stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = node.Stop(stop)
		}()
		// On PostgreSQL the node is ready once its LISTEN session subscribes.
		waitUntil(t, ctx, func() bool { return node.Ready(ctx) == nil })
		if database.IsPostgres() != node.store.ListenerSubscribed() {
			t.Fatalf("ready with listener subscribed = %v", node.store.ListenerSubscribed())
		}

		events, stop := node.SubscribeEphemeral()
		defer stop()
		if err := node.store.PublishEphemeral(ctx, "activity", downloadProgressKind, map[string]any{
			"type": downloadProgressKind, "resource": "download", "id": "d1", "progress": 0.5,
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case event := <-events:
			if event.Type != downloadProgressKind || event.Topic != "activity" || event.Permission != "activity:read" || event.Cursor != "" {
				t.Fatalf("event = %+v", event)
			}
		case <-ctx.Done():
			t.Fatal("no ephemeral event")
		}

		node.Drain()
		if err := node.Ready(ctx); !errors.Is(err, errDraining) {
			t.Fatalf("draining node ready: %v", err)
		}
	})
}
