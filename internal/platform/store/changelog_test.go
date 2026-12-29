package store_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestPruneChangeLogKeepsRecentAndNewest(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	stale := now.Add(-20 * time.Minute)
	for i := range 4 {
		at := now
		if i < 2 {
			at = stale
		}
		if err := db.Catalog.Event.Create().
			SetType("test").
			SetTopic("topic").
			SetData([]byte(`{}`)).
			SetCreatedAt(at).
			Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := store.PruneChangeLog(ctx, db.Catalog, db.State.DB, now, 10*time.Minute, 2)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Fatalf("pruned %d stale rows, want 2", deleted)
	}
	if left, err := db.Catalog.Event.Query().Count(ctx); err != nil || left != 2 {
		t.Fatalf("events left = %d", left)
	}
}

func TestChangeCursorRoundTrip(t *testing.T) {
	for _, cursor := range []store.ChangeCursor{{}, {Seq: 42}, {Seq: 9223372036854775807}, {TxID: 1, Seq: 0}, {TxID: 750, Seq: 42}, {TxID: 1 << 40, Seq: 1 << 50}} {
		parsed, err := store.ParseChangeCursor(cursor.String())
		if err != nil || parsed != cursor {
			t.Fatalf("round trip %+v via %q = %+v, %v", cursor, cursor.String(), parsed, err)
		}
	}
	if !(store.ChangeCursor{Seq: 9}).Before(store.ChangeCursor{TxID: 1, Seq: 1}) ||
		!(store.ChangeCursor{TxID: 2, Seq: 9}).Before(store.ChangeCursor{TxID: 3, Seq: 1}) {
		t.Fatal("cursor order is not (txid, seq)")
	}
	for _, bad := range []string{"", "-1", "1a", "00000000000000000000001"} {
		if _, err := store.ParseChangeCursor(bad); err == nil {
			t.Fatalf("parsed invalid cursor %q", bad)
		}
	}
}

func TestChangeLogSQLiteOrderAuditAndBounds(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.NodeID = "node-a"
	db.Audience = func(topic, kind string, _ json.RawMessage) *store.Audience {
		if kind == "scoped" {
			return &store.Audience{Permission: "library:read", Kind: "movie"}
		}
		return nil
	}
	for _, kind := range []string{"plain", "scoped", "plain"} {
		if err := db.Transact(ctx, func(tx *store.Tx) error { return tx.Publish(ctx, "topic", kind, map[string]string{}) }); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := store.ReadChangeLog(ctx, db.State.DB, store.ChangeCursor{}, 10)
	if err != nil || len(rows) != 3 {
		t.Fatalf("rows = %v, %v", rows, err)
	}
	for i, row := range rows {
		if row.Cursor.TxID != 0 || row.Cursor.Seq != int64(i+1) || row.OriginNode != "node-a" {
			t.Fatalf("row %d = %+v", i, row)
		}
	}
	if rows[1].Audience == nil || rows[1].Audience.Permission != "library:read" || rows[0].Audience != nil {
		t.Fatalf("audiences = %+v, %+v", rows[0].Audience, rows[1].Audience)
	}
	oldest, newest, err := store.ChangeLogBounds(ctx, db.State.DB)
	if err != nil || oldest != 1 || newest != (store.ChangeCursor{Seq: 3}) {
		t.Fatalf("bounds = %d, %+v, %v", oldest, newest, err)
	}
	if lag, err := store.ChangeLogLag(ctx, db.State.DB); err != nil || lag != 0 {
		t.Fatalf("SQLite lag = %v, %v", lag, err)
	}
	after, err := store.ReadChangeLog(ctx, db.State.DB, rows[0].Cursor, 10)
	if err != nil || len(after) != 2 || after[0].Cursor != rows[1].Cursor {
		t.Fatalf("resume = %v, %v", after, err)
	}
}

// TestPostgresChangeLogOutOfOrderCommit covers PLT-068–069 with two stores
// acting as nodes. Writer A takes a sequence number first but commits after
// writer B. Readers must not deliver B until A commits, and must then
// deliver A before B, so no cursor can skip A.
func TestPostgresChangeLogOutOfOrderCommit(t *testing.T) {
	ctx := t.Context()
	config := store.PostgreSQL(storetest.PostgresDSN(t))
	nodeA, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer nodeA.Close()
	nodeB, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer nodeB.Close()

	// A committed baseline row from the store's publish path.
	nodeA.NodeID = "node-a"
	if err := nodeA.Transact(ctx, func(tx *store.Tx) error { return tx.Publish(ctx, "topic", "baseline", map[string]string{}) }); err != nil {
		t.Fatal(err)
	}
	// The watermark is cluster-wide, so an unrelated open transaction on the
	// server can briefly hold committed rows back.
	base := readChangesEventually(t, nodeB, store.ChangeCursor{}, 1)
	if len(base) != 1 || base[0].Cursor.TxID == 0 || base[0].OriginNode != "node-a" {
		t.Fatalf("baseline = %+v", base)
	}
	cursor := base[0].Cursor

	// Raw writers model publishers that do not share the catalog row lock.
	insert := `INSERT INTO events (type, topic, data, created_at, txid, origin_node)
		VALUES ($1, 'topic', '{}', now(), pg_current_xact_id()::text::bigint, '') RETURNING id`
	slow, err := nodeA.State.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Rollback()
	var slowID, fastID int64
	if err := slow.QueryRowContext(ctx, insert, "slow").Scan(&slowID); err != nil {
		t.Fatal(err)
	}
	fast, err := nodeB.State.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := fast.QueryRowContext(ctx, insert, "fast").Scan(&fastID); err != nil {
		t.Fatal(err)
	}
	if err := fast.Commit(); err != nil {
		t.Fatal(err)
	}
	if fastID <= slowID {
		t.Fatalf("sequence order %d, %d", slowID, fastID)
	}
	for _, node := range []*store.Store{nodeA, nodeB} {
		held, err := store.ReadChangeLog(ctx, node.State.DB, cursor, 10)
		if err != nil || len(held) != 0 {
			t.Fatalf("delivered %+v while an older writer is open: %v", held, err)
		}
		if _, newest, err := store.ChangeLogBounds(ctx, node.State.DB); err != nil || newest != cursor {
			t.Fatalf("newest deliverable = %+v, %v", newest, err)
		}
	}
	// Lag reports the held-back committed row.
	time.Sleep(20 * time.Millisecond)
	if lag, err := store.ChangeLogLag(ctx, nodeB.State.DB); err != nil || lag <= 0 {
		t.Fatalf("lag = %v, %v", lag, err)
	}
	if err := slow.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, node := range []*store.Store{nodeA, nodeB} {
		rows := readChangesEventually(t, node, cursor, 2)
		if len(rows) != 2 || rows[0].Type != "slow" || rows[1].Type != "fast" {
			t.Fatalf("delivery after commit = %+v", rows)
		}
		// The SSE ID from either node resumes on the other.
		parsed, err := store.ParseChangeCursor(rows[0].Cursor.String())
		if err != nil {
			t.Fatal(err)
		}
		rest, err := store.ReadChangeLog(ctx, nodeA.State.DB, parsed, 10)
		if err != nil || len(rest) != 1 || rest[0].Type != "fast" {
			t.Fatalf("resume = %+v, %v", rest, err)
		}
	}
	// A bare sequence (an older client or node) resolves to its row.
	resolved, err := store.ResolveChangeCursor(ctx, nodeB.State.DB, store.ChangeCursor{Seq: slowID})
	if err != nil || resolved.TxID == 0 || resolved.Seq != slowID {
		t.Fatalf("resolved = %+v, %v", resolved, err)
	}
}

// TestPostgresChangeTailerWakesOnDoorbell checks that a commit on one node
// rings bonnyread_events on another and that the other node's tailer
// delivers the change (PLT-069, PLT-073).
func TestPostgresChangeTailerWakesOnDoorbell(t *testing.T) {
	ctx := t.Context()
	config := store.PostgreSQL(storetest.PostgresDSN(t))
	writer, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	reader, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	rang := make(chan string, 8)
	got := make(chan []store.ChangeRow, 8)
	tailer := &store.ChangeTailer{Store: reader, Interval: 100 * time.Millisecond, OnChanges: func(rows []store.ChangeRow) { got <- rows }}
	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		reader.Listen(runCtx, func(channel string) {
			select {
			case rang <- channel:
			default:
			}
		}, store.EventsChannel)
	}()
	go func() {
		defer wg.Done()
		if err := tailer.Run(runCtx); err != nil {
			t.Error(err)
		}
	}()
	defer func() {
		cancel()
		wg.Wait()
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !reader.ListenerSubscribed() {
		if time.Now().After(deadline) {
			t.Fatal("listener did not subscribe")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Connecting wakes every subscriber once; drain that wake.
	time.Sleep(100 * time.Millisecond)
	for len(rang) > 0 {
		<-rang
	}
	changed := tailer.Changed()
	if err := writer.Transact(ctx, func(tx *store.Tx) error { return tx.Publish(ctx, "topic", "woken", map[string]string{}) }); err != nil {
		t.Fatal(err)
	}
	select {
	case channel := <-rang:
		if channel != store.EventsChannel {
			t.Fatalf("channel = %q", channel)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("commit did not ring the doorbell")
	}
	select {
	case rows := <-got:
		if len(rows) != 1 || rows[0].Type != "woken" {
			t.Fatalf("rows = %+v", rows)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("tailer did not deliver the change")
	}
	select {
	case <-changed:
	case <-time.After(time.Second):
		t.Fatal("Changed was not closed")
	}
	if tailer.Cursor().TxID == 0 {
		t.Fatalf("tailer cursor = %+v", tailer.Cursor())
	}
}

func readChangesEventually(t *testing.T, node *store.Store, after store.ChangeCursor, want int) []store.ChangeRow {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		rows, err := store.ReadChangeLog(t.Context(), node.State.DB, after, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) >= want || time.Now().After(deadline) {
			return rows
		}
		time.Sleep(20 * time.Millisecond)
	}
}
