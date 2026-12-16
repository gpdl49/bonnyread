package libraryscan

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/store"
	"time"
)

// ErrLeaseLost is returned by Fence when the holder no longer owns the
// lease token (PLT-058).
var ErrLeaseLost = errors.New("lease lost")

// Lease defaults (PLT-059).
const (
	DefaultLeaseTTL    = 15 * time.Second
	DefaultLeaseFollow = 2 * time.Second
)

// Lease is a held lease and the token that fences its writes.
type Lease struct {
	Name  string
	Token int64
}

// Leases implements the lease table protocol of PLT-056 to PLT-058 on the
// `leases` table. PostgreSQL uses its database clock. SQLite keeps its existing
// node-local clock.
type Leases struct {
	DB   *sql.DB
	Node string
	TTL  time.Duration
	// Now is the wall clock written to the table. Tests replace it.
	Now func() time.Time
}

func (leases *Leases) ttl() time.Duration {
	if leases.TTL > 0 {
		return leases.TTL
	}
	return DefaultLeaseTTL
}

func (leases *Leases) now() int64 {
	if leases.Now != nil {
		return leases.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

// Acquire takes the lease if it is free, expired or already held by this
// node, and returns the new token (PLT-056).
func (leases *Leases) Acquire(ctx context.Context, name string) (Lease, bool, error) {
	tx, err := leases.DB.BeginTx(ctx, nil)
	if err != nil {
		return Lease{}, false, err
	}
	defer tx.Rollback()
	postgres := store.IsPostgresDB(leases.DB)
	if _, err := tx.ExecContext(ctx, store.Bind(postgres, "INSERT INTO leases (id, holder_node, token, acquired_at_ms, renewed_at_ms, expires_at_ms) VALUES (?, '', 0, 0, 0, 0) ON CONFLICT (id) DO NOTHING"), name); err != nil {
		return Lease{}, false, err
	}
	now := leases.now()
	var token int64
	if postgres {
		err = tx.QueryRowContext(ctx, `WITH instant AS (SELECT floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint AS ms)
			UPDATE leases SET holder_node = $1, token = token + 1, acquired_at_ms = ms, renewed_at_ms = ms,
				expires_at_ms = ms + $2 FROM instant
			WHERE id = $3 AND (expires_at_ms < ms OR holder_node = $1) RETURNING token`,
			leases.Node, leases.ttl().Milliseconds(), name).Scan(&token)
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE leases SET holder_node = ?, token = token + 1, acquired_at_ms = ?, renewed_at_ms = ?, expires_at_ms = ?
			WHERE id = ? AND (expires_at_ms < ? OR holder_node = ?) RETURNING token`,
			leases.Node, now, now, now+leases.ttl().Milliseconds(), name, now, leases.Node).Scan(&token)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Lease{}, false, nil
	}
	if err != nil {
		return Lease{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Lease{}, false, err
	}
	return Lease{Name: name, Token: token}, true, nil
}

// Renew extends a held lease. ok=false means another node took it.
func (leases *Leases) Renew(ctx context.Context, lease Lease) (bool, error) {
	now := leases.now()
	query := "UPDATE leases SET renewed_at_ms = ?, expires_at_ms = ? WHERE id = ? AND holder_node = ? AND token = ?"
	args := []any{now, now + leases.ttl().Milliseconds(), lease.Name, leases.Node, lease.Token}
	if store.IsPostgresDB(leases.DB) {
		query = `WITH instant AS (SELECT floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint AS ms)
			UPDATE leases SET renewed_at_ms = ms, expires_at_ms = ms + $1 FROM instant
			WHERE id = $2 AND holder_node = $3 AND token = $4 AND expires_at_ms >= ms`
		args = []any{leases.ttl().Milliseconds(), lease.Name, leases.Node, lease.Token}
	}
	result, err := leases.DB.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

// Release frees a held lease so a follower can take it at once.
func (leases *Leases) Release(ctx context.Context, lease Lease) error {
	_, err := leases.DB.ExecContext(ctx, store.Bind(store.IsPostgresDB(leases.DB), "UPDATE leases SET holder_node = '', expires_at_ms = 0 WHERE id = ? AND holder_node = ? AND token = ?"),
		lease.Name, leases.Node, lease.Token)
	return err
}

// Fence fails a transaction whose write was caused by leased work when the
// lease's token changed (PLT-058).
func Fence(ctx context.Context, tx *sql.Tx, lease Lease, postgres ...bool) error {
	var token int64
	query := "SELECT token FROM leases WHERE id = ?"
	if len(postgres) != 0 && postgres[0] {
		query = `SELECT token FROM leases WHERE id = $1 AND holder_node <> ''
			AND expires_at_ms >= floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint FOR UPDATE`
	}
	err := tx.QueryRowContext(ctx, query, lease.Name).Scan(&token)
	if errors.Is(err, sql.ErrNoRows) || err == nil && token != lease.Token {
		return fmt.Errorf("%w: %s", ErrLeaseLost, lease.Name)
	}
	return err
}

// Holder returns the node holding a lease and whether it is unexpired.
func (leases *Leases) Holder(ctx context.Context, name string) (string, bool, error) {
	var node string
	var expires int64
	now := leases.now()
	query := "SELECT holder_node, expires_at_ms FROM leases WHERE id = ?"
	if store.IsPostgresDB(leases.DB) {
		query = `SELECT holder_node, expires_at_ms - floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint
			FROM leases WHERE id = $1`
		now = 0
	}
	err := leases.DB.QueryRowContext(ctx, query, name).Scan(&node, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return node, err == nil && node != "" && expires >= now, err
}

// Hold follows the lease until ctx ends. While this node holds it, work
// runs with a context that is cancelled when the lease is lost or when no
// renewal has succeeded for 2/3 of the TTL on the monotonic clock
// (PLT-057). Renewal runs every TTL/3; followers poll every follow
// interval. When work returns early, the lease is released and taken again
// after one follow interval.
func (leases *Leases) Hold(ctx context.Context, name string, follow time.Duration, work func(context.Context, Lease)) {
	if follow <= 0 {
		follow = DefaultLeaseFollow
	}
	ttl := leases.ttl()
	for ctx.Err() == nil {
		lease, ok, err := leases.Acquire(ctx, name)
		if err != nil || !ok {
			sleep(ctx, follow)
			continue
		}
		leases.run(ctx, lease, ttl, work)
		// Release with a fresh context so a cancelled holder still frees the
		// lease for a follower.
		release, cancel := context.WithTimeout(context.Background(), ttl)
		_ = leases.Release(release, lease)
		cancel()
		sleep(ctx, follow)
	}
}

func (leases *Leases) run(ctx context.Context, lease Lease, ttl time.Duration, work func(context.Context, Lease)) {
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
			ok, err := leases.Renew(renewCtx, lease)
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

func sleep(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
