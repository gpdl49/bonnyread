package lease_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/lease"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series/seriestest"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// engines runs check with n independent connections to one database: SQLite
// peers on one file, or separate PostgreSQL pools acting as nodes.
func engines(t *testing.T, n int, check func(t *testing.T, dbs []*sql.DB, postgres bool)) {
	t.Run("sqlite", func(t *testing.T) {
		dir := t.TempDir()
		catalog, err := store.OpenConfigured(t.Context(), dir, store.DatabaseConfig{}, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = catalog.Close() })
		dbs := []*sql.DB{catalog.State.DB}
		for len(dbs) < n {
			dbs = append(dbs, storetest.SQLitePeer(t, dir))
		}
		check(t, dbs, false)
	})
	t.Run("postgres", func(t *testing.T) {
		config := store.PostgreSQL(storetest.PostgresDSN(t))
		var dbs []*sql.DB
		for range n {
			catalog, err := store.OpenConfigured(t.Context(), t.TempDir(), config, store.BackupOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = catalog.Close() })
			dbs = append(dbs, catalog.State.DB)
		}
		check(t, dbs, true)
	})
}

func expire(t *testing.T, db *sql.DB, postgres bool, name string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), store.Bind(postgres, "UPDATE leases SET expires_at_ms = 0 WHERE id = ?"), name); err != nil {
		t.Fatal(err)
	}
}

// TestLeaseProtocol covers acquire, renew, expiry, takeover, stale renew,
// release and fencing on the database clock (PLT-056–058, PLT-061).
func TestLeaseProtocol(t *testing.T) {
	engines(t, 2, func(t *testing.T, dbs []*sql.DB, postgres bool) {
		a := &lease.Manager{DB: dbs[0], Node: "a", TTL: 15 * time.Second}
		b := &lease.Manager{DB: dbs[1], Node: "b", TTL: 15 * time.Second}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()

		// Both holders contend for a fresh lease through independent connections.
		type outcome struct {
			node string
			held lease.Lease
			ok   bool
			err  error
		}
		start := make(chan struct{})
		results := make(chan outcome, 2)
		for _, holder := range []*lease.Manager{a, b} {
			go func() {
				<-start
				held, ok, err := holder.Acquire(ctx, "watch:contended")
				results <- outcome{holder.Node, held, ok, err}
			}()
		}
		close(start)
		left, right := <-results, <-results
		if !left.ok {
			left, right = right, left
		}
		if left.err != nil || right.err != nil || !left.ok || right.ok || left.held.Token != 1 {
			t.Fatalf("contended acquire: %+v, %+v", left, right)
		}
		if holder, live, err := b.Holder(ctx, left.held.Name); err != nil || !live || holder != left.node {
			t.Fatalf("contended holder = %s, %t, %v; want %s", holder, live, err, left.node)
		}

		first, ok, err := a.Acquire(ctx, "irc:1")
		if err != nil || !ok || first.Token != 1 {
			t.Fatalf("a acquire = %+v %v %v", first, ok, err)
		}
		if _, ok, err := b.Acquire(ctx, "irc:1"); err != nil || ok {
			t.Fatalf("b took a held lease: %v %v", ok, err)
		}
		if ok, err := a.Renew(ctx, first); err != nil || !ok {
			t.Fatalf("renew = %v %v", ok, err)
		}
		if _, ok, err := b.Acquire(ctx, "irc:1"); err != nil || ok {
			t.Fatalf("b acquire against renewed lease = %v, %v", ok, err)
		}
		// a stops renewing: b takes the expired lease with a new token, a's
		// renewal and fenced writes fail.
		expire(t, dbs[0], postgres, "irc:1")
		second, ok, err := b.Acquire(ctx, "irc:1")
		if err != nil || !ok || second.Token != 2 {
			t.Fatalf("b acquire = %+v %v %v", second, ok, err)
		}
		if ok, err := a.Renew(ctx, first); err != nil || ok {
			t.Fatalf("stale renew succeeded: %v %v", ok, err)
		}
		fence := func(m *lease.Manager, held lease.Lease) error {
			tx, err := m.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			return m.Fence(ctx, tx, held)
		}
		if err := fence(a, first); !errors.Is(err, lease.ErrLost) {
			t.Fatalf("stale fence = %v", err)
		}
		if err := a.Release(ctx, first); err != nil {
			t.Fatal(err)
		}
		if holder, live, err := a.Holder(ctx, second.Name); err != nil || !live || holder != b.Node {
			t.Fatalf("stale release affected current holder: %s, %t, %v", holder, live, err)
		}
		if err := fence(b, second); err != nil {
			t.Fatalf("current fence = %v", err)
		}
		// An expired lease no longer fences, even before anyone takes it.
		expire(t, dbs[0], postgres, "irc:1")
		if err := fence(b, second); !errors.Is(err, lease.ErrLost) {
			t.Fatalf("expired fence = %v", err)
		}
		// Release frees the lease at once.
		if _, ok, err := b.Acquire(ctx, "irc:1"); err != nil || !ok {
			t.Fatalf("b re-acquire = %v, %v", ok, err)
		}
		held, _, _ := b.Acquire(ctx, "irc:1")
		if err := b.Release(ctx, held); err != nil {
			t.Fatal(err)
		}
		third, ok, err := a.Acquire(ctx, "irc:1")
		if err != nil || !ok || third.Token <= second.Token {
			t.Fatalf("reacquire = %+v %v %v", third, ok, err)
		}
	})
}

// TestLeaseSpreadRule checks PLT-060: with six wanted leases in a pool, a
// lone member takes all six; when two more members join, renewals shed the
// excess and each node holds two; when one leaves, the others take up to
// three each. Nodes whose registry row is stopped do not count.
func TestLeaseSpreadRule(t *testing.T) {
	engines(t, 3, func(t *testing.T, dbs []*sql.DB, postgres bool) {
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		names := make([]string, 6)
		for i := range names {
			names[i] = fmt.Sprintf("watch:r%d", i)
		}
		managers := make([]*lease.Manager, 3)
		for i := range managers {
			managers[i] = &lease.Manager{DB: dbs[i], Node: fmt.Sprintf("n%d", i), TTL: 15 * time.Second, Pool: "watch:"}
			if err := (&node.Registry{DB: dbs[i], ID: managers[i].Node, Roles: []string{"worker"}}).Register(ctx); err != nil {
				t.Fatal(err)
			}
		}
		held := map[string]map[string]lease.Lease{"n0": {}, "n1": {}, "n2": {}}
		// One follow pass of one manager: acquire wanted leases, renew held
		// ones and release those it must shed.
		pass := func(m *lease.Manager) {
			t.Helper()
			for _, name := range names {
				if current, ok := held[m.Node][name]; ok {
					renewed, err := m.Renew(ctx, current)
					if err != nil {
						t.Fatal(err)
					}
					if !renewed {
						if err := m.Release(ctx, current); err != nil {
							t.Fatal(err)
						}
						delete(held[m.Node], name)
					}
					continue
				}
				got, ok, err := m.Acquire(ctx, name)
				if err != nil {
					t.Fatal(err)
				}
				if ok {
					held[m.Node][name] = got
				}
			}
		}
		counts := func() [3]int {
			return [3]int{len(held["n0"]), len(held["n1"]), len(held["n2"])}
		}
		pass(managers[0])
		if got := counts(); got != [3]int{6, 0, 0} {
			t.Fatalf("lone member holds %v", got)
		}
		for range 3 {
			pass(managers[1])
			pass(managers[2])
			pass(managers[0])
		}
		if got := counts(); got != [3]int{2, 2, 2} {
			t.Fatalf("three members hold %v", got)
		}
		// n2 leaves the pool and releases its leases.
		if err := managers[2].Leave(ctx); err != nil {
			t.Fatal(err)
		}
		for name, current := range held["n2"] {
			if err := managers[2].Release(ctx, current); err != nil {
				t.Fatal(err)
			}
			delete(held["n2"], name)
		}
		for range 2 {
			pass(managers[0])
			pass(managers[1])
		}
		if got := counts(); got != [3]int{3, 3, 0} {
			t.Fatalf("two members hold %v", got)
		}
		// A member whose node row is stopped does not count either.
		pass(managers[2])
		if err := (&node.Registry{DB: dbs[2], ID: "n2"}).Stop(ctx); err != nil {
			t.Fatal(err)
		}
		for name, current := range held["n2"] {
			if err := managers[2].Release(ctx, current); err != nil {
				t.Fatal(err)
			}
			delete(held["n2"], name)
		}
		pass(managers[0])
		pass(managers[1])
		if got := counts(); got != [3]int{3, 3, 0} {
			t.Fatalf("after stop: %v", got)
		}
		// Leases outside the pool are not balanced.
		other := &lease.Manager{DB: dbs[1], Node: "n1", Pool: "watch:"}
		if _, ok, err := other.Acquire(ctx, "irc:7"); err != nil || !ok {
			t.Fatalf("unpooled acquire = %v, %v", ok, err)
		}
	})
}

// TestLeaseHoldStopsWithoutRenewal checks PLT-057 on the database clock.
func TestLeaseHoldStopsWithoutRenewal(t *testing.T) {
	engines(t, 1, func(t *testing.T, dbs []*sql.DB, _ bool) {
		m := &lease.Manager{DB: dbs[0], Node: "a", TTL: 600 * time.Millisecond}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stopped := make(chan time.Duration, 1)
		go m.Hold(ctx, "irc:1", time.Hour, func(work context.Context, _ lease.Lease) {
			if _, err := dbs[0].Exec("UPDATE leases SET holder_node = 'gone'"); err != nil {
				t.Error(err)
			}
			start := time.Now()
			<-work.Done()
			stopped <- time.Since(start)
		})
		select {
		case elapsed := <-stopped:
			if elapsed > 600*time.Millisecond {
				t.Fatalf("work stopped after %s", elapsed)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("work never stopped")
		}
	})
}

func TestLeasePruneExpired(t *testing.T) {
	engines(t, 1, func(t *testing.T, dbs []*sql.DB, postgres bool) {
		ctx := t.Context()
		m := &lease.Manager{DB: dbs[0], Node: "a", Pool: "watch:"}
		if _, ok, err := m.Acquire(ctx, "watch:old"); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if _, ok, err := m.Acquire(ctx, "watch:live"); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if _, err := dbs[0].ExecContext(ctx, store.Bind(postgres, `UPDATE leases SET expires_at_ms = 1, wanted_until_ms = 1 WHERE id = ?`), "watch:old"); err != nil {
			t.Fatal(err)
		}
		if _, err := dbs[0].ExecContext(ctx, "UPDATE lease_members SET heartbeat_at_ms = 1"); err != nil {
			t.Fatal(err)
		}
		if n, err := lease.PruneExpired(ctx, dbs[0], time.Hour); err != nil || n != 1 {
			t.Fatalf("pruned %d, %v", n, err)
		}
		var leases, members int
		if err := dbs[0].QueryRowContext(ctx, "SELECT (SELECT count(*) FROM leases), (SELECT count(*) FROM lease_members)").Scan(&leases, &members); err != nil || leases != 1 || members != 0 {
			t.Fatalf("left %d leases, %d members, %v", leases, members, err)
		}
	})
}

// TestLeaseHeldMetric checks bonnyread_lease_held{name} (PLT-096).
func TestLeaseHeldMetric(t *testing.T) {
	engines(t, 1, func(t *testing.T, dbs []*sql.DB, postgres bool) {
		name := "metric:sqlite"
		if postgres {
			name = "metric:postgres"
		}
		m := &lease.Manager{DB: dbs[0], Node: "a", TTL: time.Minute}
		ctx, cancel := context.WithCancel(t.Context())
		held := make(chan float64, 1)
		done := make(chan struct{})
		go func() {
			defer close(done)
			m.Hold(ctx, name, time.Hour, func(work context.Context, _ lease.Lease) {
				held <- seriestest.Value("bonnyread_lease_held", map[string]string{"name": name})
				cancel()
				<-work.Done()
			})
		}()
		select {
		case value := <-held:
			if value != 1 {
				t.Fatalf("lease_held while holding = %v", value)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the lease was never held")
		}
		<-done
		if value := seriestest.Value("bonnyread_lease_held", map[string]string{"name": name}); value != 0 {
			t.Fatalf("lease_held after release = %v", value)
		}
	})
}
