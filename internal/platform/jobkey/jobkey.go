// Package jobkey implements job concurrency keys (12-platform.md PLT-033):
// a key admits at most `limit` running job attempts across every node, also
// across job kinds that share it. Each slot of a key is a row in
// concurrency_slots that a holder claims with one conditional update on the
// database clock, renews while it works and releases when it stops. A slot
// whose holder stopped renewing, such as one on a dead node, expires after
// the TTL and any node can take it.
//
// A holder string names one job attempt, so a guard is attempt-bound: Check
// fails in the completion transaction when the attempt no longer holds its
// slot, and the attempt's writes roll back with it.
//
// Library jobs use lib:title:<title_id> with one slot for their whole Plan and
// Execute (06-import.md IMP-093) and lib:root:<root_id> with the per-root
// limit around probing, copying and hashing (IMP-094).
package jobkey

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// TTL is how long a slot stays held without a renewal. Holders renew every
// TTL/3 and stop their work when no renewal succeeded for 2/3 TTL, before
// another node can take the slot (as leases do, PLT-057).
const TTL = time.Minute

// ErrLost reports that the attempt no longer holds a slot it claimed.
var ErrLost = errors.New("concurrency key slot is no longer held by this job attempt")

// Title is the concurrency key of every job that plans or executes file
// operations for a title (IMP-093).
func Title(titleID int64) string { return "lib:title:" + strconv.FormatInt(titleID, 10) }

// Root is the concurrency key that bounds heavy I/O on one root folder
// across nodes (IMP-094).
func Root(rootID string) string { return "lib:root:" + rootID }

// Holder names one River job attempt on one node.
func Holder(node string, jobID int64, attempt int) string {
	return fmt.Sprintf("job:%d:%d:%s", jobID, attempt, node)
}

// Slot is a held slot of a key.
type Slot struct {
	Key    string
	ID     string
	Holder string
}

func slotID(key string, i int) string { return key + "#" + strconv.Itoa(i) }

// clock is the database's time in Unix milliseconds (PLT-006).
func clock(postgres bool) string {
	if postgres {
		return "floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint"
	}
	return "CAST(unixepoch('subsec') * 1000 AS INTEGER)"
}

// TryAcquire tries each of the key's limit slots once and returns the first
// one it takes. A slot this holder already has is taken again. ok is false
// when every slot is held by someone else.
func TryAcquire(ctx context.Context, db *sql.DB, key string, limit int, holder string) (Slot, bool, error) {
	if limit < 1 {
		limit = 1
	}
	postgres := store.IsPostgresDB(db)
	now := clock(postgres)
	for i := range limit {
		id := slotID(key, i)
		if _, err := db.ExecContext(ctx, store.Bind(postgres,
			`INSERT INTO concurrency_slots (id, lock_until_ms) VALUES (?, 0) ON CONFLICT (id) DO NOTHING`), id); err != nil {
			return Slot{}, false, err
		}
		result, err := db.ExecContext(ctx, store.Bind(postgres, `UPDATE concurrency_slots SET lock_holder = ?, lock_until_ms = `+now+` + ?
			WHERE id = ? AND (lock_holder IS NULL OR lock_holder = ? OR lock_until_ms < `+now+`)`),
			holder, TTL.Milliseconds(), id, holder)
		if err != nil {
			return Slot{}, false, err
		}
		if n, err := result.RowsAffected(); err != nil {
			return Slot{}, false, err
		} else if n == 1 {
			return Slot{Key: key, ID: id, Holder: holder}, true, nil
		}
	}
	return Slot{}, false, nil
}

// Renew extends a held slot. It reports false when the slot has expired or
// another holder has it.
func Renew(ctx context.Context, db *sql.DB, slot Slot) (bool, error) {
	postgres := store.IsPostgresDB(db)
	now := clock(postgres)
	result, err := db.ExecContext(ctx, store.Bind(postgres, `UPDATE concurrency_slots SET lock_until_ms = `+now+` + ?
		WHERE id = ? AND lock_holder = ? AND lock_until_ms >= `+now), TTL.Milliseconds(), slot.ID, slot.Holder)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// Release frees a slot if this holder still has it. It outlives ctx so a
// cancelled holder frees its slot; a failed release expires on its own.
func Release(ctx context.Context, db *sql.DB, slot Slot) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	postgres := store.IsPostgresDB(db)
	_, _ = db.ExecContext(ctx, store.Bind(postgres,
		`UPDATE concurrency_slots SET lock_holder = NULL, lock_until_ms = 0 WHERE id = ? AND lock_holder = ?`), slot.ID, slot.Holder)
}

// Check fails with ErrLost unless the slot is still held by its holder and
// unexpired. Run it in the transaction that commits the guarded work: on
// PostgreSQL it locks the slot row, so no other holder can take the slot
// before that transaction ends.
func Check(ctx context.Context, tx *sql.Tx, postgres bool, slot Slot) error {
	query := `SELECT count(*) FROM concurrency_slots WHERE id = ? AND lock_holder = ? AND lock_until_ms >= ` + clock(postgres)
	if postgres {
		query = `SELECT count(*) FROM (SELECT id FROM concurrency_slots WHERE id = ? AND lock_holder = ? AND lock_until_ms >= ` +
			clock(postgres) + ` FOR UPDATE) held`
	}
	var n int
	if err := tx.QueryRowContext(ctx, store.Bind(postgres, query), slot.ID, slot.Holder).Scan(&n); err != nil {
		return err
	}
	if n != 1 {
		return ErrLost
	}
	return nil
}

// Ring is the set of slots one job attempt holds. It renews them in the
// background and cancels the attempt's context when a renewal fails for too
// long or finds a slot taken. The zero Ring is not usable; use NewRing.
type Ring struct {
	db       *sql.DB
	postgres bool
	holder   string

	mu     sync.Mutex
	slots  []Slot
	cancel context.CancelCauseFunc
	stop   chan struct{}
	done   chan struct{}
}

// NewRing starts renewing for holder and returns the context the guarded
// work must use. Close releases every slot and stops renewing.
func NewRing(ctx context.Context, db *sql.DB, holder string) (*Ring, context.Context) {
	work, cancel := context.WithCancelCause(ctx)
	ring := &Ring{db: db, postgres: store.IsPostgresDB(db), holder: holder, cancel: cancel,
		stop: make(chan struct{}), done: make(chan struct{})}
	go ring.renew(work)
	return ring, work
}

// TryAcquire takes a slot of key for the ring's holder.
func (ring *Ring) TryAcquire(ctx context.Context, key string, limit int) (bool, error) {
	slot, ok, err := TryAcquire(ctx, ring.db, key, limit, ring.holder)
	if !ok || err != nil {
		return false, err
	}
	ring.mu.Lock()
	ring.slots = append(ring.slots, slot)
	ring.mu.Unlock()
	return true, nil
}

// Release frees the ring's slot of key early.
func (ring *Ring) Release(ctx context.Context, key string) {
	ring.mu.Lock()
	var kept []Slot
	var freed []Slot
	for _, slot := range ring.slots {
		if slot.Key == key {
			freed = append(freed, slot)
		} else {
			kept = append(kept, slot)
		}
	}
	ring.slots = kept
	ring.mu.Unlock()
	for _, slot := range freed {
		Release(ctx, ring.db, slot)
	}
}

// Check runs the package Check for every held slot in tx. A nil ring holds
// nothing and passes.
func (ring *Ring) Check(ctx context.Context, tx *sql.Tx) error {
	if ring == nil {
		return nil
	}
	ring.mu.Lock()
	slots := append([]Slot(nil), ring.slots...)
	ring.mu.Unlock()
	for _, slot := range slots {
		if err := Check(ctx, tx, ring.postgres, slot); err != nil {
			return err
		}
	}
	return nil
}

// Close stops renewing and releases every slot. A nil ring is a no-op.
func (ring *Ring) Close(ctx context.Context) {
	if ring == nil {
		return
	}
	close(ring.stop)
	<-ring.done
	ring.mu.Lock()
	slots := ring.slots
	ring.slots = nil
	ring.mu.Unlock()
	for _, slot := range slots {
		Release(ctx, ring.db, slot)
	}
	ring.cancel(context.Canceled)
}

// has reports whether slot is still in the ring; Release may have freed it
// while a renewal was in flight.
func (ring *Ring) has(slot Slot) bool {
	ring.mu.Lock()
	defer ring.mu.Unlock()
	for _, held := range ring.slots {
		if held == slot {
			return true
		}
	}
	return false
}

func (ring *Ring) renew(ctx context.Context) {
	defer close(ring.done)
	ticker := time.NewTicker(TTL / 3)
	defer ticker.Stop()
	renewed := time.Now()
	for {
		select {
		case <-ring.stop:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		ring.mu.Lock()
		slots := append([]Slot(nil), ring.slots...)
		ring.mu.Unlock()
		failed := false
		for _, slot := range slots {
			ok, err := Renew(ctx, ring.db, slot)
			if err == nil && !ok && ring.has(slot) {
				ring.cancel(ErrLost)
				return
			}
			failed = failed || err != nil
		}
		if !failed {
			renewed = time.Now()
		} else if time.Since(renewed) >= 2*TTL/3 {
			ring.cancel(ErrLost)
			return
		}
	}
}
