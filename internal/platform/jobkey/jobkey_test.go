package jobkey_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// engines runs check with two independent connections to one database:
// SQLite peers on one file, or two PostgreSQL pools acting as nodes.
func engines(t *testing.T, check func(t *testing.T, a, b *sql.DB, postgres bool)) {
	t.Run("sqlite", func(t *testing.T) {
		dir := t.TempDir()
		catalog, err := store.OpenConfigured(t.Context(), dir, store.DatabaseConfig{}, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = catalog.Close() })
		check(t, catalog.State.DB, storetest.SQLitePeer(t, dir), false)
	})
	t.Run("postgres", func(t *testing.T) {
		config := store.PostgreSQL(storetest.PostgresDSN(t))
		var dbs []*sql.DB
		for range 2 {
			catalog, err := store.OpenConfigured(t.Context(), t.TempDir(), config, store.BackupOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = catalog.Close() })
			dbs = append(dbs, catalog.State.DB)
		}
		check(t, dbs[0], dbs[1], true)
	})
}

func expire(t *testing.T, db *sql.DB, postgres bool, id string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), store.Bind(postgres, "UPDATE concurrency_slots SET lock_until_ms = 0 WHERE id = ?"), id); err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, db *sql.DB, postgres bool, slot jobkey.Slot) error {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	return jobkey.Check(t.Context(), tx, postgres, slot)
}

// TestTitleKeySerializes covers a one-slot key across two nodes: one holder
// at a time, re-entry by the same attempt, takeover after expiry, a stale
// holder failing Check and Renew, and release (PLT-033, IMP-093).
func TestTitleKeySerializes(t *testing.T) {
	engines(t, func(t *testing.T, a, b *sql.DB, postgres bool) {
		ctx := t.Context()
		key := jobkey.Title(7)
		first, second := jobkey.Holder("a", 1, 1), jobkey.Holder("b", 2, 1)
		held, ok, err := jobkey.TryAcquire(ctx, a, key, 1, first)
		if err != nil || !ok {
			t.Fatalf("first acquire = %v, %v", ok, err)
		}
		if _, ok, err := jobkey.TryAcquire(ctx, b, key, 1, second); err != nil || ok {
			t.Fatalf("second node took a held title key: %v, %v", ok, err)
		}
		if _, ok, err := jobkey.TryAcquire(ctx, a, key, 1, first); err != nil || !ok {
			t.Fatalf("re-entry = %v, %v", ok, err)
		}
		if err := check(t, a, postgres, held); err != nil {
			t.Fatalf("holder check: %v", err)
		}
		// The holder stops renewing; the other node takes the slot and the
		// former holder's commit check and renewal fail.
		expire(t, a, postgres, held.ID)
		taken, ok, err := jobkey.TryAcquire(ctx, b, key, 1, second)
		if err != nil || !ok {
			t.Fatalf("takeover = %v, %v", ok, err)
		}
		if err := check(t, a, postgres, held); !errors.Is(err, jobkey.ErrLost) {
			t.Fatalf("stale check = %v, want ErrLost", err)
		}
		if ok, err := jobkey.Renew(ctx, a, held); err != nil || ok {
			t.Fatalf("stale renew = %v, %v", ok, err)
		}
		if ok, err := jobkey.Renew(ctx, b, taken); err != nil || !ok {
			t.Fatalf("renew = %v, %v", ok, err)
		}
		// A stale release does not free the new holder's slot.
		jobkey.Release(ctx, a, held)
		if err := check(t, b, postgres, taken); err != nil {
			t.Fatalf("check after stale release: %v", err)
		}
		jobkey.Release(ctx, b, taken)
		if _, ok, err := jobkey.TryAcquire(ctx, a, key, 1, first); err != nil || !ok {
			t.Fatalf("acquire after release = %v, %v", ok, err)
		}
	})
}

// TestRootKeyLimit covers a key with two slots shared by two nodes: a third
// holder waits until one is released (IMP-094).
func TestRootKeyLimit(t *testing.T) {
	engines(t, func(t *testing.T, a, b *sql.DB, postgres bool) {
		ctx := t.Context()
		key := jobkey.Root("tv")
		one, ok, err := jobkey.TryAcquire(ctx, a, key, 2, jobkey.Holder("a", 1, 1))
		if err != nil || !ok {
			t.Fatalf("slot 1 = %v, %v", ok, err)
		}
		two, ok, err := jobkey.TryAcquire(ctx, b, key, 2, jobkey.Holder("b", 2, 1))
		if err != nil || !ok || two.ID == one.ID {
			t.Fatalf("slot 2 = %+v, %v, %v", two, ok, err)
		}
		third := jobkey.Holder("a", 3, 1)
		if _, ok, err := jobkey.TryAcquire(ctx, a, key, 2, third); err != nil || ok {
			t.Fatalf("third holder exceeded the root limit: %v, %v", ok, err)
		}
		jobkey.Release(ctx, b, two)
		if got, ok, err := jobkey.TryAcquire(ctx, a, key, 2, third); err != nil || !ok || got.ID != two.ID {
			t.Fatalf("after release = %+v, %v, %v", got, ok, err)
		}
	})
}

// TestRing covers the attempt's slot set: Check passes while held, an early
// release frees one key, a stolen slot fails Check, and Close frees the rest
// and ends the work context.
func TestRing(t *testing.T) {
	engines(t, func(t *testing.T, a, b *sql.DB, postgres bool) {
		ctx := t.Context()
		ring, work := jobkey.NewRing(ctx, a, jobkey.Holder("a", 9, 2))
		for _, key := range []string{jobkey.Title(1), jobkey.Root("r")} {
			if ok, err := ring.TryAcquire(work, key, 1); err != nil || !ok {
				t.Fatalf("acquire %s = %v, %v", key, ok, err)
			}
		}
		withTx := func(fn func(*sql.Tx) error) error {
			tx, err := a.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			return fn(tx)
		}
		if err := withTx(func(tx *sql.Tx) error { return ring.Check(ctx, tx) }); err != nil {
			t.Fatal(err)
		}
		ring.Release(ctx, jobkey.Root("r"))
		if _, ok, err := jobkey.TryAcquire(ctx, b, jobkey.Root("r"), 1, "other"); err != nil || !ok {
			t.Fatalf("released root slot = %v, %v", ok, err)
		}
		expire(t, a, postgres, jobkey.Title(1)+"#0")
		if _, ok, err := jobkey.TryAcquire(ctx, b, jobkey.Title(1), 1, "other"); err != nil || !ok {
			t.Fatalf("takeover = %v, %v", ok, err)
		}
		if err := withTx(func(tx *sql.Tx) error { return ring.Check(ctx, tx) }); !errors.Is(err, jobkey.ErrLost) {
			t.Fatalf("check after takeover = %v", err)
		}
		ring.Close(ctx)
		if !errors.Is(work.Err(), context.Canceled) {
			t.Fatalf("work context after Close = %v", work.Err())
		}
	})
}
