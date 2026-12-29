// Package lease is the platform lease API for long-lived connections
// (PLT-055–061): database-backed ownership with monotonic fencing tokens on
// SQLite and PostgreSQL alike, renewal and holder self-stop, Fence for writes
// caused by leased work, and the spread rule that balances a pool of leases
// across nodes without a coordinator.
package lease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// ErrLost is returned by Fence when the holder no longer owns the lease
// token (PLT-058).
var ErrLost = errors.New("lease lost")

// Defaults (PLT-059).
const (
	DefaultTTL    = 15 * time.Second
	DefaultFollow = 2 * time.Second
	// memberWindow is how recently a pool member must have followed.
	memberWindow = 30 * time.Second
)

// Lease is a held lease and the token that fences its writes.
type Lease struct {
	Name  string
	Token int64
}

// Manager follows leases for one node. All times are database time in epoch
// milliseconds (PLT-006).
type Manager struct {
	DB   *sql.DB
	Node string
	TTL  time.Duration
	// Pool, when set, is the name prefix of the leases this manager
	// balances (for example "watch:"). A node then takes a free lease only
	// while it holds at most ceil(wanted leases / live members) of the pool
	// and sheds leases above that share at renewal (PLT-060).
	Pool string

	wakeMu sync.Mutex
	wake   chan struct{}
}

func (m *Manager) ttl() time.Duration {
	if m.TTL > 0 {
		return m.TTL
	}
	return DefaultTTL
}

func (m *Manager) postgres() bool { return store.IsPostgresDB(m.DB) }

var dollarParam = regexp.MustCompile(`\$(\d+)`)

// numbered converts PostgreSQL $N parameters to SQLite's ?N form.
func numbered(postgres bool, query string) string {
	if postgres {
		return query
	}
	return dollarParam.ReplaceAllString(query, "?$1")
}

// Millis is the database clock in epoch milliseconds.
func Millis(postgres bool) string {
	if postgres {
		return "floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint"
	}
	return "CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER)"
}

// capacity computes the pool quota for node $1 with prefix $2: the number
// of wanted leases in the pool divided by live members, rounded up.
func capacity(postgres bool) string {
	now := Millis(postgres)
	ceil := "ceil((SELECT count(*) FROM wanted)::numeric / greatest((SELECT count(*) FROM members), 1))::bigint"
	prefix := "left(id, length($2)) = $2"
	members := `SELECT m.node_id FROM lease_members m LEFT JOIN nodes n ON n.id = m.node_id, instant
		WHERE m.pool = $2 AND m.heartbeat_at_ms >= ms - 30000 AND coalesce(n.stopped_at_ms, 0) = 0`
	if !postgres {
		ceil = "((SELECT count(*) FROM wanted) + max((SELECT count(*) FROM members), 1) - 1) / max((SELECT count(*) FROM members), 1)"
		prefix = "substr(id, 1, length($2)) = $2"
	}
	return `WITH instant AS (SELECT ` + now + ` AS ms),
		wanted AS (SELECT id FROM leases, instant WHERE ` + prefix + ` AND (wanted_until_ms >= ms OR expires_at_ms >= ms)),
		members AS (` + members + `),
		capacity AS (SELECT ms, ` + ceil + ` AS max_held FROM instant),
		held AS (SELECT id FROM leases, instant WHERE ` + prefix + ` AND holder_node = $1 AND expires_at_ms >= ms)`
}

// Acquire takes the lease if it is free, expired or already held by this
// node, and returns the new token (PLT-056). With a Pool it also applies
// the spread rule (PLT-060).
func (m *Manager) Acquire(ctx context.Context, name string) (Lease, bool, error) {
	tx, err := m.DB.BeginTx(ctx, nil)
	if err != nil {
		return Lease{}, false, err
	}
	defer tx.Rollback()
	postgres := m.postgres()
	balanced := m.Pool != "" && len(name) >= len(m.Pool) && name[:len(m.Pool)] == m.Pool
	if postgres && balanced {
		// Serialize the count-and-acquire decision across followers. Use the
		// same lock order as store.Transact followed by Fence.
		if _, err := tx.ExecContext(ctx, "SELECT version FROM bonnyread_atlas_revisions ORDER BY version LIMIT 1 FOR UPDATE"); err != nil {
			return Lease{}, false, err
		}
	}
	now := Millis(postgres)
	// Insert-or-ignore, and record that this node wants the lease.
	if _, err := tx.ExecContext(ctx, store.Bind(postgres, `INSERT INTO leases
		(id, holder_node, token, acquired_at_ms, renewed_at_ms, expires_at_ms, wanted_until_ms)
		VALUES (?, '', 0, 0, 0, 0, `+now+` + ?) ON CONFLICT (id) DO UPDATE SET wanted_until_ms = excluded.wanted_until_ms`),
		name, m.ttl().Milliseconds()); err != nil {
		return Lease{}, false, err
	}
	if balanced {
		if err := m.join(ctx, tx); err != nil {
			return Lease{}, false, err
		}
	}
	var token int64
	if balanced {
		err = tx.QueryRowContext(ctx, numbered(postgres, capacity(postgres)+`
			UPDATE leases SET holder_node = $1, token = token + 1, acquired_at_ms = (SELECT ms FROM capacity),
				renewed_at_ms = (SELECT ms FROM capacity), expires_at_ms = (SELECT ms FROM capacity) + $3
			WHERE id = $4 AND (holder_node = $1 AND expires_at_ms >= (SELECT ms FROM capacity) OR
				expires_at_ms < (SELECT ms FROM capacity) AND (SELECT count(*) FROM held) < (SELECT max_held FROM capacity))
			RETURNING token`), m.Node, m.Pool, m.ttl().Milliseconds(), name).Scan(&token)
	} else {
		err = tx.QueryRowContext(ctx, numbered(postgres, `WITH instant AS (SELECT `+now+` AS ms)
			UPDATE leases SET holder_node = $1, token = token + 1, acquired_at_ms = (SELECT ms FROM instant),
				renewed_at_ms = (SELECT ms FROM instant), expires_at_ms = (SELECT ms FROM instant) + $2
			WHERE id = $3 AND (expires_at_ms < (SELECT ms FROM instant) OR holder_node = $1) RETURNING token`),
			m.Node, m.ttl().Milliseconds(), name).Scan(&token)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Lease{}, false, tx.Commit()
	}
	if err != nil {
		return Lease{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Lease{}, false, err
	}
	return Lease{Name: name, Token: token}, true, nil
}

// join refreshes this node's pool membership.
func (m *Manager) join(ctx context.Context, tx interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}) error {
	postgres := m.postgres()
	_, err := tx.ExecContext(ctx, store.Bind(postgres, `INSERT INTO lease_members (id, pool, node_id, heartbeat_at_ms)
		VALUES (?, ?, ?, `+Millis(postgres)+`) ON CONFLICT (id) DO UPDATE SET heartbeat_at_ms = excluded.heartbeat_at_ms`),
		m.Pool+" "+m.Node, m.Pool, m.Node)
	return err
}

// Leave removes this node from its pool so the remaining members rebalance
// at once, and wakes them on PostgreSQL.
func (m *Manager) Leave(ctx context.Context) error {
	if m.Pool == "" {
		return nil
	}
	postgres := m.postgres()
	query := "DELETE FROM lease_members WHERE id = ?"
	if postgres {
		query = `WITH removed AS (DELETE FROM lease_members WHERE id = $1 RETURNING id)
			SELECT pg_notify('` + store.WatchLeaseChannel + `', current_schema()) FROM removed`
	}
	_, err := m.DB.ExecContext(ctx, store.Bind(postgres, query), m.Pool+" "+m.Node)
	return err
}

// Renew extends a held lease. ok=false means another node took it or, in a
// pool, that this node holds more than its share and should release it.
func (m *Manager) Renew(ctx context.Context, lease Lease) (bool, error) {
	postgres := m.postgres()
	now := Millis(postgres)
	balanced := m.Pool != "" && len(lease.Name) >= len(m.Pool) && lease.Name[:len(m.Pool)] == m.Pool
	query := `WITH instant AS (SELECT ` + now + ` AS ms)
		UPDATE leases SET renewed_at_ms = (SELECT ms FROM instant), expires_at_ms = (SELECT ms FROM instant) + $2,
			wanted_until_ms = (SELECT ms FROM instant) + $2
		WHERE id = $3 AND holder_node = $1 AND token = $4 AND expires_at_ms >= (SELECT ms FROM instant)`
	args := []any{m.Node, m.ttl().Milliseconds(), lease.Name, lease.Token}
	if balanced {
		// A holder that only renews still counts as a pool member.
		if err := m.join(ctx, m.DB); err != nil {
			return false, err
		}
		query = capacity(postgres) + `
		UPDATE leases SET renewed_at_ms = (SELECT ms FROM capacity), expires_at_ms = (SELECT ms FROM capacity) + $3,
			wanted_until_ms = (SELECT ms FROM capacity) + $3
		WHERE id = $4 AND holder_node = $1 AND token = $5 AND expires_at_ms >= (SELECT ms FROM capacity)
			AND id IN (SELECT id FROM held ORDER BY id LIMIT (SELECT max_held FROM capacity))`
		args = []any{m.Node, m.Pool, m.ttl().Milliseconds(), lease.Name, lease.Token}
	}
	result, err := m.DB.ExecContext(ctx, numbered(postgres, query), args...)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

// Release frees a held lease so a follower can take it at once, and sends
// NOTIFY bonnyread_lease on PostgreSQL (PLT-059).
func (m *Manager) Release(ctx context.Context, lease Lease) error {
	update := "UPDATE leases SET holder_node = '', expires_at_ms = 0 WHERE id = ? AND holder_node = ? AND token = ?"
	postgres := m.postgres()
	if postgres {
		// Publish only when this token actually released the row. PostgreSQL
		// sends the notice when the statement commits.
		update = "WITH released AS (" + store.Bind(true, update) +
			" RETURNING id) SELECT pg_notify('" + store.WatchLeaseChannel + "', current_schema()) FROM released"
	}
	_, err := m.DB.ExecContext(ctx, update, lease.Name, m.Node, lease.Token)
	return err
}

// Fence fails a transaction whose write was caused by leased work when the
// lease's token changed or the lease expired (PLT-058). On PostgreSQL it
// locks the lease row until the transaction ends, so a takeover waits for
// the fenced write to commit.
func Fence(ctx context.Context, tx *sql.Tx, lease Lease, postgres bool) error {
	query := "SELECT token FROM leases WHERE id = ? AND holder_node <> '' AND expires_at_ms >= " + Millis(false)
	if postgres {
		query = "SELECT token FROM leases WHERE id = $1 AND holder_node <> '' AND expires_at_ms >= " + Millis(true) + " FOR UPDATE"
	}
	var token int64
	err := tx.QueryRowContext(ctx, query, lease.Name).Scan(&token)
	if errors.Is(err, sql.ErrNoRows) || err == nil && token != lease.Token {
		return fmt.Errorf("%w: %s", ErrLost, lease.Name)
	}
	return err
}

// Fence is the manager's dialect-aware form of the package Fence.
func (m *Manager) Fence(ctx context.Context, tx *sql.Tx, lease Lease) error {
	return Fence(ctx, tx, lease, m.postgres())
}

// Holder returns the node holding a lease and whether it is unexpired.
func (m *Manager) Holder(ctx context.Context, name string) (string, bool, error) {
	postgres := m.postgres()
	var node string
	var remaining int64
	err := m.DB.QueryRowContext(ctx, store.Bind(postgres,
		"SELECT holder_node, expires_at_ms - "+Millis(postgres)+" FROM leases WHERE id = ?"), name).Scan(&node, &remaining)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return node, err == nil && node != "" && remaining >= 0, err
}

// Hold follows the lease until ctx ends. While this node holds it, work runs
// with a context that is cancelled when the lease is lost or when no renewal
// has succeeded for 2/3 of the TTL on the monotonic clock (PLT-057).
// Renewal runs every TTL/3; followers poll every follow interval or when
// woken. When work returns, the lease is released and taken again after one
// follow interval.
func (m *Manager) Hold(ctx context.Context, name string, follow time.Duration, work func(context.Context, Lease)) {
	if follow <= 0 {
		follow = DefaultFollow
	}
	ttl := m.ttl()
	for ctx.Err() == nil {
		wake := m.wakeChannel()
		lease, ok, err := m.Acquire(ctx, name)
		if err != nil || !ok {
			wait(ctx, follow, wake)
			continue
		}
		m.run(ctx, lease, ttl, work)
		// Release with a fresh context so a cancelled holder still frees the
		// lease for a follower.
		release, cancel := context.WithTimeout(context.Background(), ttl)
		_ = m.Release(release, lease)
		cancel()
		wait(ctx, follow, nil)
	}
}

// Wake has broadcast semantics so all local followers recheck their leases.
func (m *Manager) Wake() {
	m.wakeMu.Lock()
	defer m.wakeMu.Unlock()
	if m.wake != nil {
		close(m.wake)
		m.wake = nil
	}
}

func (m *Manager) wakeChannel() <-chan struct{} {
	m.wakeMu.Lock()
	defer m.wakeMu.Unlock()
	if m.wake == nil {
		m.wake = make(chan struct{})
	}
	return m.wake
}

func (m *Manager) run(ctx context.Context, lease Lease, ttl time.Duration, work func(context.Context, Lease)) {
	series.LeaseHeld(lease.Name, true)
	defer series.LeaseHeld(lease.Name, false)
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		work(workCtx, lease)
	}()
	ticker := time.NewTicker(ttl / 3)
	defer ticker.Stop()
	renewed := time.Now() // monotonic
	for {
		select {
		case <-done:
			return
		case <-ctx.Done():
			cancel()
			<-done
			return
		case <-ticker.C:
			renewCtx, renewCancel := context.WithTimeout(ctx, ttl/3)
			ok, err := m.Renew(renewCtx, lease)
			renewCancel()
			switch {
			case err == nil && ok:
				renewed = time.Now()
			case err == nil && !ok, time.Since(renewed) >= 2*ttl/3:
				cancel()
				<-done
				return
			}
		}
	}
}

// Sleep waits for d or until ctx ends.
func Sleep(ctx context.Context, d time.Duration) { wait(ctx, d, nil) }

func wait(ctx context.Context, d time.Duration, wake <-chan struct{}) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-wake:
	case <-timer.C:
	}
}

// PruneExpired deletes lease rows that nobody holds or wants and member rows
// that stopped heartbeating, older than age (PLT-108).
func PruneExpired(ctx context.Context, db *sql.DB, age time.Duration) (int64, error) {
	postgres := store.IsPostgresDB(db)
	now := Millis(postgres)
	result, err := db.ExecContext(ctx, store.Bind(postgres, `DELETE FROM leases
		WHERE expires_at_ms < `+now+` - ? AND wanted_until_ms < `+now+` - ?`), age.Milliseconds(), age.Milliseconds())
	if err != nil {
		return 0, err
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	_, err = db.ExecContext(ctx, store.Bind(postgres, "DELETE FROM lease_members WHERE heartbeat_at_ms < "+now+" - ?"),
		max(age, memberWindow).Milliseconds())
	return deleted, err
}
