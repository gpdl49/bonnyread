package store_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func eventLogCount(t *testing.T, db *store.Store) int {
	t.Helper()
	var n int
	if err := db.State.DB.QueryRowContext(t.Context(), "SELECT count(*) FROM events").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func receive(t *testing.T, ch <-chan store.EphemeralChange) store.EphemeralChange {
	t.Helper()
	select {
	case change := <-ch:
		return change
	case <-time.After(10 * time.Second):
		t.Fatal("no ephemeral change arrived")
	}
	return store.EphemeralChange{}
}

func quiet(t *testing.T, ch <-chan store.EphemeralChange) {
	t.Helper()
	select {
	case change := <-ch:
		t.Fatalf("unexpected ephemeral change %+v", change)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestEphemeralChangesSkipTheLog checks that ephemeral changes reach local
// subscribers without an event_log row, and that an oversized change becomes
// a resync notice (PLT-071).
func TestEphemeralChangesSkipTheLog(t *testing.T) {
	db, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Audience = func(topic, kind string, _ json.RawMessage) *store.Audience {
		return &store.Audience{Permission: topic + ":read"}
	}
	before := eventLogCount(t, db)
	changes, stop := db.SubscribeEphemeral(4)
	defer stop()
	if err := db.PublishEphemeral(t.Context(), "activity", "download.progress", map[string]any{"id": "d1", "progress": 0.5}); err != nil {
		t.Fatal(err)
	}
	change := receive(t, changes)
	if change.Topic != "activity" || change.Kind != "download.progress" || change.Resync ||
		change.Audience == nil || change.Audience.Permission != "activity:read" || !strings.Contains(string(change.Payload), `"progress":0.5`) {
		t.Fatalf("change = %+v", change)
	}
	big := strings.Repeat("x", store.EphemeralLimit)
	if err := db.PublishEphemeral(t.Context(), "activity", "download.progress", map[string]string{"blob": big}); err != nil {
		t.Fatal(err)
	}
	if change := receive(t, changes); !change.Resync || change.Payload != nil || change.Topic != "activity" {
		t.Fatalf("oversized change = %+v", change)
	}
	if after := eventLogCount(t, db); after != before {
		t.Fatalf("event_log grew from %d to %d", before, after)
	}
	// A full subscriber loses changes instead of blocking the publisher.
	for range 10 {
		if err := db.PublishEphemeral(t.Context(), "activity", "download.progress", map[string]int{"n": 1}); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	stop()
}

// TestPostgresEphemeralChangesReachPeers checks that a peer receives an
// ephemeral change through the bonnyread_events payload, that the
// publishing node does not receive its own change twice, and that nothing
// is written to event_log (PLT-071).
func TestPostgresEphemeralChangesReachPeers(t *testing.T) {
	ctx := t.Context()
	config := store.PostgreSQL(storetest.PostgresDSN(t))
	open := func() *store.Store {
		db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	writer, reader := open(), open()
	// Both nodes share a node ID; process origins still keep them apart.
	writer.NodeID, reader.NodeID = "local", "local"
	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for _, db := range []*store.Store{writer, reader} {
		wg.Go(func() { db.Listen(runCtx, func(string) {}, store.EventsChannel) })
	}
	defer func() {
		cancel()
		wg.Wait()
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !reader.ListenerSubscribed() || !writer.ListenerSubscribed() {
		if time.Now().After(deadline) {
			t.Fatal("listeners did not subscribe")
		}
		time.Sleep(10 * time.Millisecond)
	}
	before := eventLogCount(t, writer)
	remote, stopRemote := reader.SubscribeEphemeral(8)
	defer stopRemote()
	local, stopLocal := writer.SubscribeEphemeral(8)
	defer stopLocal()
	if err := writer.PublishEphemeral(ctx, "activity", "download.progress", map[string]any{"id": "d1", "progress": 0.25}); err != nil {
		t.Fatal(err)
	}
	for name, ch := range map[string]<-chan store.EphemeralChange{"peer": remote, "publisher": local} {
		change := receive(t, ch)
		var body struct {
			ID       string  `json:"id"`
			Progress float64 `json:"progress"`
		}
		if json.Unmarshal(change.Payload, &body) != nil || body.ID != "d1" || body.Progress != 0.25 || change.Kind != "download.progress" {
			t.Fatalf("%s got %+v", name, change)
		}
	}
	quiet(t, local)
	if err := writer.PublishEphemeral(ctx, "activity", "download.progress", map[string]string{"blob": strings.Repeat("x", store.EphemeralLimit)}); err != nil {
		t.Fatal(err)
	}
	if change := receive(t, remote); !change.Resync || change.Topic != "activity" {
		t.Fatalf("peer got %+v for an oversized change", change)
	}
	if after := eventLogCount(t, writer); after != before {
		t.Fatalf("event_log grew from %d to %d", before, after)
	}
}
