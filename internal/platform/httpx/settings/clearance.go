package settings

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/claim"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type ClearanceStore struct {
	DB *sql.DB
	// Node identifies this node in claims (PLT-062). Empty uses a per-process ID.
	Node string
}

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
	row := claim.Row{
		Table: "solver_clearances",
		Node:  s.Node,
		Key:   []claim.Column{{Name: "origin", Value: key.Origin}, {Name: "egress", Value: key.Egress}},
		Set:   []claim.Column{{Name: "lock_solver_id", Value: solverID}},
		// Capacity is checked in the same write as the claim so requests for
		// different origins cannot overbook the same solver.
		Guard:     "(SELECT count(*) FROM solver_clearances WHERE lock_solver_id = ? AND lock_until_ms > {now}) < ?",
		GuardArgs: []any{solverID, capacity},
	}
	var clearance httpx.Clearance
	err := claim.Do(ctx, s.DB, row, hold, func(ctx context.Context) (bool, error) {
		var err error
		clearance, err = s.Get(ctx, key)
		return err == nil && clearance.Cookie != nil && clearance.Revision != stale, err
	}, func(ctx context.Context, held claim.Claim) error {
		var err error
		clearance, err = s.store(ctx, key, held, solve)
		return err
	})
	return clearance, err
}

// store solves the challenge and saves the result while the claim is held.
func (s ClearanceStore) store(ctx context.Context, key httpx.ClearanceKey, held claim.Claim,
	solve func(context.Context) (httpx.Clearance, error)) (httpx.Clearance, error) {
	clearance, err := solve(ctx)
	if err != nil || clearance.Cookie == nil {
		return clearance, errors.Join(httpx.ErrSolve, err)
	}
	clearance.Revision = held.Holder
	// The claim's context ends with the claim, and lock_holder rejects a write
	// after another caller has taken it over.
	result, err := s.DB.ExecContext(ctx, store.Bind(store.IsPostgresDB(s.DB), `UPDATE solver_clearances
		SET cookie = ?, user_agent = ?, expires_at_ms = ?, revision = ?
		WHERE origin = ? AND egress = ? AND lock_holder = ?`),
		clearance.Cookie.Value, clearance.UserAgent, clearance.ExpiresAt.UnixMilli(), clearance.Revision,
		key.Origin, key.Egress, held.Holder)
	if err != nil {
		return httpx.Clearance{}, err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return httpx.Clearance{}, errors.Join(httpx.ErrSolve, err)
	}
	return clearance, nil
}
