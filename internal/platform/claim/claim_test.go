package claim_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/claim"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// testNodes returns two separate connection pools on one database holding a
// disposable claim table.
func testNodes(t *testing.T, run func(t *testing.T, first, second *sql.DB)) {
	t.Helper()
	setup := func(t *testing.T, first, second *sql.DB) {
		if _, err := first.ExecContext(t.Context(), `CREATE TABLE claim_test_rows (
			name text NOT NULL PRIMARY KEY, kind text NOT NULL, result text NOT NULL DEFAULT '',
			slot text NULL, lock_holder text NULL, lock_until_ms bigint NOT NULL DEFAULT 0)`); err != nil {
			t.Fatal(err)
		}
		run(t, first, second)
	}
	t.Run("sqlite", func(t *testing.T) {
		dir := t.TempDir()
		primary, err := store.Open(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = primary.Close() })
		setup(t, primary.State.DB, storetest.SQLitePeer(t, dir))
	})
	t.Run("postgres", func(t *testing.T) {
		config, err := store.ParseDatabaseConfig(storetest.PostgresDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		var pools [2]*sql.DB
		for i := range pools {
			db, closeDB, err := config.OpenPostgresDB(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(closeDB)
			pools[i] = db
		}
		setup(t, pools[0], pools[1])
	})
}

func testRow(node, name string) claim.Row {
	return claim.Row{Table: "claim_test_rows", Node: node,
		Key: []claim.Column{{Name: "name", Value: name}}, Defaults: []claim.Column{{Name: "kind", Value: "test"}}}
}

func lockState(t *testing.T, db *sql.DB, name string) (holder sql.NullString, until int64) {
	t.Helper()
	if err := db.QueryRowContext(t.Context(), store.Bind(store.IsPostgresDB(db),
		"SELECT lock_holder, lock_until_ms FROM claim_test_rows WHERE name = ?"), name).Scan(&holder, &until); err != nil {
		t.Fatal(err)
	}
	return holder, until
}

func TestRowClaimSingleFlightAcrossNodes(t *testing.T) {
	testNodes(t, func(t *testing.T, first, second *sql.DB) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		var running, calls atomic.Int32
		var wait sync.WaitGroup
		for i := range 8 {
			db, node := first, "node-a"
			if i%2 == 1 {
				db, node = second, "node-b"
			}
			wait.Go(func() {
				err := claim.Do(ctx, db, testRow(node, "login"), 10*time.Second, nil,
					func(_ context.Context, held claim.Claim) error {
						if running.Add(1) != 1 {
							t.Error("two holders ran at once")
						}
						defer running.Add(-1)
						if !strings.HasPrefix(held.Holder, node+":") {
							t.Errorf("holder %q does not name %s", held.Holder, node)
						}
						calls.Add(1)
						time.Sleep(20 * time.Millisecond)
						return nil
					})
				if err != nil {
					t.Error(err)
				}
			})
		}
		wait.Wait()
		if calls.Load() != 8 {
			t.Fatalf("got %d calls, want 8", calls.Load())
		}
		if holder, until := lockState(t, first, "login"); holder.Valid || until != 0 {
			t.Fatalf("claim was not released: %v until %d", holder, until)
		}
	})
}

func TestRowClaimSkipsWorkAnotherNodeCompleted(t *testing.T) {
	testNodes(t, func(t *testing.T, first, second *sql.DB) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		done := func(db *sql.DB) func(context.Context) (bool, error) {
			return func(ctx context.Context) (bool, error) {
				var result string
				err := db.QueryRowContext(ctx, "SELECT result FROM claim_test_rows WHERE name = 'login'").Scan(&result)
				return result != "", err
			}
		}
		var calls atomic.Int32
		started, finish := make(chan struct{}), make(chan struct{})
		results := make(chan error, 2)
		go func() {
			results <- claim.Do(ctx, first, testRow("node-a", "login"), 10*time.Second, done(first),
				func(ctx context.Context, _ claim.Claim) error {
					calls.Add(1)
					close(started)
					<-finish
					_, err := first.ExecContext(ctx, "UPDATE claim_test_rows SET result = 'session' WHERE name = 'login'")
					return err
				})
		}()
		<-started
		go func() {
			results <- claim.Do(ctx, second, testRow("node-b", "login"), 10*time.Second, done(second),
				func(context.Context, claim.Claim) error { calls.Add(1); return nil })
		}()
		select {
		case err := <-results:
			t.Fatalf("a caller returned while the claim was held: %v", err)
		case <-time.After(200 * time.Millisecond):
		}
		close(finish)
		for range 2 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("got %d calls, want 1", calls.Load())
		}
	})
}

// A result can arrive between the last look before claiming and the claim.
func TestRowClaimRereadsAfterClaiming(t *testing.T) {
	testNodes(t, func(t *testing.T, first, _ *sql.DB) {
		var checks int
		err := claim.Do(t.Context(), first, testRow("node-a", "login"), 0,
			func(context.Context) (bool, error) { checks++; return checks > 1, nil },
			func(context.Context, claim.Claim) error { t.Error("work ran after the re-read"); return nil })
		if err != nil || checks != 2 {
			t.Fatalf("got %d checks, %v", checks, err)
		}
		if holder, _ := lockState(t, first, "login"); holder.Valid {
			t.Fatalf("claim was not released: %v", holder)
		}
	})
}

func TestRowClaimExpiryTakeoverAndStaleRelease(t *testing.T) {
	testNodes(t, func(t *testing.T, first, second *sql.DB) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		// node-a overruns its claim without releasing it, as a stalled or
		// crashed holder would.
		started, finish := make(chan struct{}), make(chan struct{})
		stale := make(chan error, 1)
		go func() {
			stale <- claim.Do(ctx, first, testRow("node-a", "solve"), 300*time.Millisecond, nil,
				func(work context.Context, _ claim.Claim) error {
					close(started)
					<-finish
					return work.Err()
				})
		}()
		<-started
		err := claim.Do(ctx, second, testRow("node-b", "solve"), 10*time.Second, nil,
			func(_ context.Context, held claim.Claim) error {
				close(finish)
				if err := <-stale; !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("expired holder's context: %v", err)
				}
				holder, _ := lockState(t, second, "solve")
				if holder.String != held.Holder {
					t.Errorf("stale release changed the holder to %v", holder)
				}
				return nil
			})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestRowClaimDeadlineAndCancelledHolderRelease(t *testing.T) {
	testNodes(t, func(t *testing.T, first, second *sql.DB) {
		holderCtx, cancelHolder := context.WithCancel(t.Context())
		defer cancelHolder()
		started := make(chan struct{})
		result := make(chan error, 1)
		go func() {
			result <- claim.Do(holderCtx, first, testRow("node-a", "login"), 0, nil,
				func(ctx context.Context, _ claim.Claim) error {
					close(started)
					<-ctx.Done()
					return ctx.Err()
				})
		}()
		<-started
		_, until := lockState(t, first, "login")
		if left := time.Until(time.UnixMilli(until)); left < 50*time.Second || left > 70*time.Second {
			t.Fatalf("default hold leaves %v, want about %v", left, claim.DefaultMaxHold)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		began := time.Now()
		err := claim.Do(ctx, second, testRow("node-b", "login"), 0, nil,
			func(context.Context, claim.Claim) error { t.Error("waiter ran"); return nil })
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 2*time.Second {
			t.Fatalf("got %v after %v", err, time.Since(began))
		}
		cancelHolder()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if holder, _ := lockState(t, first, "login"); holder.Valid {
			t.Fatalf("cancelled holder did not release: %v", holder)
		}
	})
}

// A guard caps claims across rows, and the claim's extra columns are cleared
// on release.
func TestRowClaimGuardAndSetColumns(t *testing.T) {
	testNodes(t, func(t *testing.T, first, second *sql.DB) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		var running, calls atomic.Int32
		var wait sync.WaitGroup
		for i, name := range []string{"a", "b", "c", "d"} {
			db := first
			if i%2 == 1 {
				db = second
			}
			row := testRow("", name)
			row.Set = []claim.Column{{Name: "slot", Value: "solver"}}
			row.Guard = "(SELECT count(*) FROM claim_test_rows WHERE slot = ? AND lock_until_ms > {now}) < ?"
			row.GuardArgs = []any{"solver", 1}
			wait.Go(func() {
				err := claim.Do(ctx, db, row, 10*time.Second, nil, func(context.Context, claim.Claim) error {
					if running.Add(1) != 1 {
						t.Error("guard admitted two holders")
					}
					defer running.Add(-1)
					calls.Add(1)
					time.Sleep(50 * time.Millisecond)
					return nil
				})
				if err != nil {
					t.Error(err)
				}
			})
		}
		wait.Wait()
		var slots int
		if err := first.QueryRowContext(ctx, "SELECT count(slot) FROM claim_test_rows").Scan(&slots); err != nil {
			t.Fatal(err)
		}
		if calls.Load() != 4 || slots != 0 {
			t.Fatalf("got %d calls and %d slots still set", calls.Load(), slots)
		}
	})
}

func TestRowClaimDoesNotRecreateDeletedRow(t *testing.T) {
	testNodes(t, func(t *testing.T, first, second *sql.DB) {
		ctx := t.Context()
		if _, err := first.ExecContext(ctx, "INSERT INTO claim_test_rows (name, kind) VALUES ('login', 'test')"); err != nil {
			t.Fatal(err)
		}
		row := testRow("node-a", "login")
		row.ExistingOnly = true
		checks := 0
		err := claim.Do(ctx, first, row, 5*time.Second, func(ctx context.Context) (bool, error) {
			checks++
			if checks == 1 {
				// Delete between the caller's initial check and the claim.
				_, err := second.ExecContext(ctx, "DELETE FROM claim_test_rows WHERE name = 'login'")
				return false, err
			}
			var ignored string
			return false, first.QueryRowContext(ctx, "SELECT name FROM claim_test_rows WHERE name = 'login'").Scan(&ignored)
		}, func(context.Context, claim.Claim) error {
			t.Error("work claimed a deleted row")
			return nil
		})
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("claim of deleted row: %v", err)
		}
		// Also exercise a stale caller first arriving after deletion.
		err = claim.Do(ctx, second, row, 5*time.Second, func(ctx context.Context) (bool, error) {
			var ignored string
			return false, second.QueryRowContext(ctx, "SELECT name FROM claim_test_rows WHERE name = 'login'").Scan(&ignored)
		}, func(context.Context, claim.Claim) error {
			t.Error("work recreated a deleted row")
			return nil
		})
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("claim of already deleted row: %v", err)
		}
	})
}
