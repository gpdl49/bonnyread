package settings

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/gpdl49/bonnyread/internal/httpx"
	"github.com/gpdl49/bonnyread/internal/store"
)

type ClearanceStore struct{ DB *sql.DB }

func (s ClearanceStore) Get(ctx context.Context, key httpx.ClearanceKey) (httpx.Clearance, error) {
	var c httpx.Clearance
	var cookie string
	var expires int64
	err := s.DB.QueryRowContext(ctx, store.Bind(store.IsPostgresDB(s.DB), `SELECT cookie, user_agent, expires_at_ms, revision
		FROM solver_clearances WHERE origin = ? AND egress = ?`), key.Origin, key.Egress).
		Scan(&cookie, &c.UserAgent, &expires, &c.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	c.ExpiresAt = time.UnixMilli(expires)
	if cookie != "" && time.Now().Before(c.ExpiresAt) {
		c.Cookie = &http.Cookie{Name: "cf_clearance", Value: cookie}
	}
	return c, nil
}

func (s ClearanceStore) Solve(ctx context.Context, key httpx.ClearanceKey, stale, solverID string, capacity int, hold time.Duration,
	solve func(context.Context) (httpx.Clearance, error)) (httpx.Clearance, error) {
	// Capacity is checked in the same SQLite write as the claim so requests
	// for different origins cannot overbook the same solver.
	if _, err := s.DB.ExecContext(ctx, store.Bind(store.IsPostgresDB(s.DB), `INSERT INTO solver_clearances (origin, egress)
		VALUES (?, ?) ON CONFLICT(origin, egress) DO NOTHING`), key.Origin, key.Egress); err != nil {
		return httpx.Clearance{}, err
	}
	nonce := uuid.NewString()
	wait := 50 * time.Millisecond
	for {
		current, err := s.Get(ctx, key)
		if err != nil {
			return current, err
		}
		if current.Cookie != nil && current.Revision != stale {
			return current, nil
		}
		now := time.Now()
		result, err := s.claim(ctx, key, solverID, nonce, capacity, now, hold)
		if err != nil {
			return current, err
		}
		claimed, err := result.RowsAffected()
		if err != nil {
			return current, err
		}
		if claimed == 1 {
			claimCtx, cancel := context.WithDeadline(ctx, now.Add(hold))
			defer cancel()
			return s.solveClaim(claimCtx, key, stale, nonce, solve)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return current, ctx.Err()
		case <-timer.C:
			wait = min(wait*2, 500*time.Millisecond)
		}
	}
}

func (s ClearanceStore) claim(ctx context.Context, key httpx.ClearanceKey, solverID, nonce string, capacity int, now time.Time, hold time.Duration) (sql.Result, error) {
	query := `UPDATE solver_clearances
		SET lock_holder = ?, lock_until_ms = ?, lock_solver_id = ?
		WHERE origin = ? AND egress = ?
		AND (lock_holder IS NULL OR lock_until_ms <= ?)
		AND (SELECT count(*) FROM solver_clearances
			WHERE lock_solver_id = ? AND lock_until_ms > ?) < ?`
	args := []any{nonce, now.Add(hold).UnixMilli(), solverID, key.Origin, key.Egress,
		now.UnixMilli(), solverID, now.UnixMilli(), capacity}
	if !store.IsPostgresDB(s.DB) {
		return s.DB.ExecContext(ctx, query, args...)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// The capacity limit spans different origin rows. Hold this lock only
	// for the claim, releasing it before the solver request.
	if _, err := tx.ExecContext(ctx, "LOCK TABLE solver_clearances IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, store.Bind(true, query), args...)
	if err != nil {
		return nil, err
	}
	return result, tx.Commit()
}

func (s ClearanceStore) solveClaim(ctx context.Context, key httpx.ClearanceKey, stale, nonce string,
	solve func(context.Context) (httpx.Clearance, error)) (httpx.Clearance, error) {
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, _ = s.DB.ExecContext(releaseCtx, store.Bind(store.IsPostgresDB(s.DB), `UPDATE solver_clearances
			SET lock_holder = NULL, lock_solver_id = NULL, lock_until_ms = 0
			WHERE origin = ? AND egress = ? AND lock_holder = ?`), key.Origin, key.Egress, nonce)
	}()
	current, err := s.Get(ctx, key)
	if err != nil || (current.Cookie != nil && current.Revision != stale) {
		return current, err
	}
	clearance, err := solve(ctx)
	if err != nil || clearance.Cookie == nil {
		return clearance, errors.Join(httpx.ErrSolve, err)
	}
	clearance.Revision = nonce
	result, err := s.DB.ExecContext(ctx, store.Bind(store.IsPostgresDB(s.DB), `UPDATE solver_clearances
		SET cookie = ?, user_agent = ?, expires_at_ms = ?, revision = ?
		WHERE origin = ? AND egress = ? AND lock_holder = ? AND lock_until_ms > ?`),
		clearance.Cookie.Value, clearance.UserAgent, clearance.ExpiresAt.UnixMilli(), nonce,
		key.Origin, key.Egress, nonce, time.Now().UnixMilli())
	if err != nil {
		return httpx.Clearance{}, err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return httpx.Clearance{}, errors.Join(httpx.ErrSolve, err)
	}
	return clearance, nil
}
