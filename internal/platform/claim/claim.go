// Package claim provides the row-claim single-flight primitive of PLT-062: a
// short cross-node critical section held by a conditional update of the shared
// row it protects. It uses neither advisory locks nor platform leases.
package claim

import (
	"context"
	"database/sql"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// DefaultMaxHold is how long a claim lasts when the caller names no limit.
const DefaultMaxHold = time.Minute

const (
	firstBackoff = 50 * time.Millisecond
	maxBackoff   = 500 * time.Millisecond
	releaseLimit = 2 * time.Second
)

// processNode identifies holders whose Row names no node.
var processNode = uuid.NewString()

// Column is a column name and its value. Names are SQL identifiers fixed by
// the calling code, never input.
type Column struct {
	Name  string
	Value any
}

// Row describes the row a claim guards. The table needs a unique index on the
// key columns, a nullable text column `lock_holder` and a
// `lock_until_ms` bigint of Unix milliseconds. Every column that is neither a
// key nor in Defaults needs a database default or must accept NULL.
type Row struct {
	Table string
	Key   []Column
	// Defaults are written only when the row does not exist yet.
	Defaults []Column
	// ExistingOnly lets a caller create the row under its own transaction.
	// Its done callback must handle a missing row.
	ExistingOnly bool
	// Node identifies this node in lock_holder. Empty uses a per-process ID.
	Node string
	// Set columns are written by the claim and set to NULL on release.
	Set []Column
	// Guard is an optional further condition on the claim, such as a capacity
	// limit, with `?` placeholders for GuardArgs. `{now}` stands for the
	// database clock in Unix milliseconds. A guard may read other rows, so on
	// PostgreSQL the claim locks the table until it commits.
	Guard     string
	GuardArgs []any
}

// Claim is a held claim. Writes made by the work can be fenced with
// `lock_holder = Holder`.
type Claim struct{ Holder string }

// Do runs fn while this caller alone holds the row's claim, waiting with
// backoff while another caller holds it until ctx ends. The row is inserted
// first if it is missing and ExistingOnly is false.
//
// done re-reads the row and reports that the work is no longer needed, in
// which case fn does not run and Do returns nil. It is called after claiming,
// as PLT-062 requires, and before each attempt so that waiters return as soon
// as the result is stored. It may be nil.
//
// fn's context ends no later than the claim expires, maxHold after claiming.
// maxHold of zero or less means DefaultMaxHold.
func Do(ctx context.Context, db *sql.DB, row Row, maxHold time.Duration,
	done func(context.Context) (bool, error), fn func(context.Context, Claim) error) error {
	if maxHold <= 0 {
		maxHold = DefaultMaxHold
	}
	node := row.Node
	if node == "" {
		node = processNode
	}
	held := Claim{Holder: node + ":" + uuid.NewString()}
	postgres := store.IsPostgresDB(db)
	if !row.ExistingOnly {
		if err := insert(ctx, db, postgres, row); err != nil {
			return contextError(ctx, err)
		}
	}
	finished := func() (bool, error) {
		if done == nil {
			return false, nil
		}
		return done(ctx)
	}
	backoff := firstBackoff
	for {
		if ok, err := finished(); ok || err != nil {
			return contextError(ctx, err)
		}
		// The local deadline starts before the database stamps lock_until_ms,
		// so the work's context cannot outlast the claim.
		deadline := time.Now().Add(maxHold)
		claimed, err := take(ctx, db, postgres, row, held, maxHold)
		if err != nil {
			// The update may have committed before the error reached us.
			release(ctx, db, postgres, row, held)
			return contextError(ctx, err)
		}
		if claimed {
			defer release(ctx, db, postgres, row, held)
			if ok, err := finished(); ok || err != nil {
				return contextError(ctx, err)
			}
			work, cancel := context.WithDeadline(ctx, deadline)
			defer cancel()
			return fn(work, held)
		}
		timer := time.NewTimer(backoff/2 + rand.N(backoff/2))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func contextError(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// clock is the database's time in Unix milliseconds (PLT-006). PostgreSQL uses
// clock_timestamp() because now() is frozen at the start of a transaction that
// may then wait for a lock.
func clock(postgres bool) string {
	if postgres {
		return "floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint"
	}
	return "CAST(unixepoch('subsec') * 1000 AS INTEGER)"
}

func insert(ctx context.Context, db *sql.DB, postgres bool, row Row) error {
	var names, keys []string
	var args []any
	for _, column := range slices.Concat(row.Key, row.Defaults) {
		names = append(names, quote(column.Name))
		args = append(args, column.Value)
	}
	for _, column := range row.Key {
		keys = append(keys, quote(column.Name))
	}
	query := "INSERT INTO " + quote(row.Table) + " (" + strings.Join(names, ", ") + ") VALUES (" +
		strings.TrimSuffix(strings.Repeat("?, ", len(args)), ", ") +
		") ON CONFLICT (" + strings.Join(keys, ", ") + ") DO NOTHING"
	_, err := db.ExecContext(ctx, store.Bind(postgres, query), args...)
	return err
}

// take is the single conditional update that claims the row.
func take(ctx context.Context, db *sql.DB, postgres bool, row Row, held Claim, maxHold time.Duration) (bool, error) {
	now := clock(postgres)
	set := []string{"lock_holder = ?", "lock_until_ms = " + now + " + ?"}
	args := []any{held.Holder, maxHold.Milliseconds()}
	for _, column := range row.Set {
		set = append(set, quote(column.Name)+" = ?")
		args = append(args, column.Value)
	}
	where, keys := match(row)
	args = append(args, keys...)
	where += " AND (lock_holder IS NULL OR lock_until_ms < " + now + ")"
	if row.Guard != "" {
		where += " AND (" + strings.ReplaceAll(row.Guard, "{now}", now) + ")"
		args = append(args, row.GuardArgs...)
	}
	query := store.Bind(postgres, "UPDATE "+quote(row.Table)+" SET "+strings.Join(set, ", ")+" WHERE "+where)

	var result sql.Result
	var err error
	if !postgres || row.Guard == "" {
		result, err = db.ExecContext(ctx, query, args...)
	} else {
		var tx *sql.Tx
		if tx, err = db.BeginTx(ctx, nil); err != nil {
			return false, err
		}
		defer tx.Rollback()
		if _, err = tx.ExecContext(ctx, "LOCK TABLE "+quote(row.Table)+" IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return false, err
		}
		if result, err = tx.ExecContext(ctx, query, args...); err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

// release clears the claim if this holder still has it. It outlives ctx so a
// cancelled holder frees the row. A failed release is not reported because the
// claim expires on its own and the work has already finished.
func release(ctx context.Context, db *sql.DB, postgres bool, row Row, held Claim) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseLimit)
	defer cancel()
	set := []string{"lock_holder = NULL", "lock_until_ms = 0"}
	for _, column := range row.Set {
		set = append(set, quote(column.Name)+" = NULL")
	}
	where, args := match(row)
	_, _ = db.ExecContext(ctx, store.Bind(postgres, "UPDATE "+quote(row.Table)+" SET "+strings.Join(set, ", ")+
		" WHERE "+where+" AND lock_holder = ?"), append(args, held.Holder)...)
}

func match(row Row) (string, []any) {
	conditions := make([]string, len(row.Key))
	args := make([]any, len(row.Key))
	for i, column := range row.Key {
		conditions[i] = quote(column.Name) + " = ?"
		args[i] = column.Value
	}
	return strings.Join(conditions, " AND "), args
}

func quote(name string) string { return `"` + name + `"` }
