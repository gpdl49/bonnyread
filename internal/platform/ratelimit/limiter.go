// Package ratelimit is the shared rate limiter (PLT-126 to PLT-132). Each
// rate key has a minimum spacing between requests, quota windows divided into
// lanes, and a cooldown.
//
// On PostgreSQL the state of a global key lives in the database and is timed
// by the database clock (PLT-006), so one limit covers every node. A per_node
// key is kept in memory. On SQLite, which has one node, spacing and cooldown
// are in memory and quota usage is persisted (PLT-132).
package ratelimit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// ErrUnknownKey means the key was not registered with this Limiter.
var ErrUnknownKey = errors.New("unknown rate key")

// ErrBudget is a quota denial (PLT-129).
type ErrBudget struct {
	Key, Lane, Quota string
	RetryAt          time.Time
}

func (e *ErrBudget) Error() string {
	return fmt.Sprintf("rate key %q: lane %q has no %q budget until %s", e.Key, e.Lane, e.Quota, e.RetryAt.UTC().Format(time.RFC3339))
}

// ErrCooldown is a denial while the key cools down (PLT-131).
type ErrCooldown struct {
	Key    string
	Until  time.Time
	Reason string
}

func (e *ErrCooldown) Error() string {
	return fmt.Sprintf("rate key %q is cooling down until %s: %s", e.Key, e.Until.UTC().Format(time.RFC3339), e.Reason)
}

// ErrDeadline means the next free slot is past the caller's deadline
// (PLT-128). It matches context.DeadlineExceeded.
type ErrDeadline struct {
	Key  string
	Slot time.Time
}

func (e *ErrDeadline) Error() string {
	return fmt.Sprintf("rate key %q: next slot %s is past the deadline", e.Key, e.Slot.UTC().Format(time.RFC3339Nano))
}

func (e *ErrDeadline) Is(target error) bool { return target == context.DeadlineExceeded }

// Reservation is a granted request slot.
type Reservation struct {
	Key, Lane string
	Slot      time.Time
}

// Limiter enforces the registered rate keys against one database.
type Limiter struct {
	// Now is the node clock, used for all state that is not coordinated
	// through PostgreSQL. Tests replace it.
	Now func() time.Time

	db       *sql.DB
	postgres bool
	mu       sync.Mutex
	keys     map[string]*keyState
}

type keyState struct {
	// serial orders reservations of keys that are spaced in memory.
	serial sync.Mutex

	// mu guards the fields below.
	mu     sync.Mutex
	config KeyConfig
	next   time.Time
	until  time.Time
	reason string
	usage  map[bucket]int // per_node keys on PostgreSQL only
}

// New returns a Limiter on a migrated catalog database.
func New(db *sql.DB) *Limiter {
	return &Limiter{db: db, postgres: store.IsPostgresDB(db), keys: map[string]*keyState{}}
}

func (limiter *Limiter) now() time.Time {
	if limiter.Now != nil {
		return limiter.Now()
	}
	return time.Now()
}

// inDatabase reports whether spacing and cooldown are coordinated in the
// database.
func (limiter *Limiter) inDatabase(config KeyConfig) bool {
	return limiter.postgres && config.Scope == Global
}

// Register adds a key or replaces its configuration. Usage, the next slot and
// a running cooldown are kept. Each node registers the keys it uses.
func (limiter *Limiter) Register(ctx context.Context, config KeyConfig) error {
	config = config.clone()
	if err := config.validate(); err != nil {
		return err
	}
	quotas, lanes, err := config.columns()
	if err != nil {
		return err
	}
	if _, err := limiter.db.ExecContext(ctx, store.Bind(limiter.postgres, `
		INSERT INTO rate_limit_key (key, scope, interval_ms, next_slot_at, quotas, lanes)
		VALUES (?, ?, ?, CURRENT_TIMESTAMP, ?, ?)
		ON CONFLICT (key) DO UPDATE SET scope = excluded.scope, interval_ms = excluded.interval_ms,
			quotas = excluded.quotas, lanes = excluded.lanes`),
		config.Key, string(config.Scope), config.intervalMillis(), quotas, lanes); err != nil {
		return fmt.Errorf("register rate key %q: %w", config.Key, err)
	}
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	state := limiter.keys[config.Key]
	if state == nil {
		state = &keyState{usage: map[bucket]int{}}
		limiter.keys[config.Key] = state
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.config = config
	return nil
}

func (limiter *Limiter) key(name string) (*keyState, KeyConfig, error) {
	limiter.mu.Lock()
	state := limiter.keys[name]
	limiter.mu.Unlock()
	if state == nil {
		return nil, KeyConfig{}, fmt.Errorf("%w: %q", ErrUnknownKey, name)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return state, state.config, nil
}

// Acquire takes one request slot and one unit of every quota, then waits for
// the slot. It returns *ErrCooldown, *ErrBudget or *ErrDeadline without
// consuming anything. A caller whose context ends, or whose key starts to
// cool down, while it waits has spent its slot and budget. Do not call it
// inside a database transaction.
func (limiter *Limiter) Acquire(ctx context.Context, key, lane string) (Reservation, error) {
	return limiter.acquire(ctx, key, lane, nil)
}

// AcquireQuotas is Acquire for a request that counts against only the named
// quotas of the key. Spacing and cooldown still cover the whole key, so that
// different kinds of request to one service share them.
func (limiter *Limiter) AcquireQuotas(ctx context.Context, key, lane string, quotas ...string) (Reservation, error) {
	if len(quotas) == 0 {
		return Reservation{}, fmt.Errorf("rate key %q: no quota named", key)
	}
	return limiter.acquire(ctx, key, lane, quotas)
}

func (limiter *Limiter) acquire(ctx context.Context, key, lane string, only []string) (Reservation, error) {
	reservation, err := limiter.reserve(ctx, key, lane, only)
	var budget *ErrBudget
	var cooling *ErrCooldown
	var deadline *ErrDeadline
	// Only refusals of a registered key count, so the key label stays bounded.
	switch {
	case errors.As(err, &budget):
		series.RateDenied(key, series.DenialBudget)
	case errors.As(err, &cooling):
		series.RateDenied(key, series.DenialCooldown)
	case errors.As(err, &deadline):
		series.RateDenied(key, series.DenialDeadline)
	}
	return reservation, err
}

func (limiter *Limiter) reserve(ctx context.Context, key, lane string, only []string) (Reservation, error) {
	state, config, err := limiter.key(key)
	if err != nil {
		return Reservation{}, err
	}
	if only != nil {
		selected := make([]Quota, 0, len(only))
		for _, name := range only {
			i := slices.IndexFunc(config.Quotas, func(quota Quota) bool { return quota.Name == name })
			if i < 0 {
				return Reservation{}, fmt.Errorf("rate key %q has no quota %q", key, name)
			}
			selected = append(selected, config.Quotas[i])
		}
		config.Quotas = selected
	}
	if !config.hasLane(lane) {
		return Reservation{}, fmt.Errorf("rate key %q has no lane %q", key, lane)
	}
	if err := ctx.Err(); err != nil {
		return Reservation{}, err
	}
	var slot time.Time
	var wait time.Duration
	if limiter.inDatabase(config) {
		slot, wait, err = limiter.reserveShared(ctx, config, lane)
	} else {
		slot, wait, err = limiter.reserveLocal(ctx, state, config, lane)
	}
	if err != nil {
		return Reservation{}, err
	}
	reservation := Reservation{Key: key, Lane: lane, Slot: slot}
	if wait <= 0 {
		return reservation, nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	started := time.Now()
	select {
	case <-ctx.Done():
		series.RateWaited(key, time.Since(started))
		return Reservation{}, ctx.Err()
	case <-timer.C:
	}
	series.RateWaited(key, time.Since(started))
	// A cooldown set by any node while this caller was queued still applies.
	if err := limiter.cooling(ctx, state, config); err != nil {
		return Reservation{}, err
	}
	return reservation, nil
}

// pastDeadline compares a wait rather than timestamps, so that the database
// and node clocks are never mixed.
func pastDeadline(ctx context.Context, wait time.Duration) bool {
	deadline, ok := ctx.Deadline()
	return ok && wait > 0 && wait >= time.Until(deadline)
}

// reserveShared reserves a global key on PostgreSQL. The slot update locks the
// key row until commit, so quota checks of one key are serialized across nodes
// and cannot over-run.
func (limiter *Limiter) reserveShared(ctx context.Context, config KeyConfig, lane string) (time.Time, time.Duration, error) {
	tx, err := limiter.db.BeginTx(ctx, nil)
	if err != nil {
		return time.Time{}, 0, err
	}
	defer tx.Rollback()
	var slot, now time.Time
	var until sql.NullTime
	var reason sql.NullString
	// The slot reservation of PLT-128.
	err = tx.QueryRowContext(ctx, `
		UPDATE rate_limit_key
		SET next_slot_at = greatest(next_slot_at, now()) + $1::double precision * interval '1 second'
		WHERE key = $2
		RETURNING next_slot_at - $1::double precision * interval '1 second', now(), cooldown_until, cooldown_reason`,
		config.Interval.Seconds(), config.Key).Scan(&slot, &now, &until, &reason)
	if err != nil {
		return time.Time{}, 0, fmt.Errorf("reserve a slot of rate key %q: %w", config.Key, err)
	}
	if until.Valid && until.Time.After(now) {
		return time.Time{}, 0, &ErrCooldown{Key: config.Key, Until: until.Time, Reason: reason.String}
	}
	wait := slot.Sub(now)
	if pastDeadline(ctx, wait) {
		return time.Time{}, 0, &ErrDeadline{Key: config.Key, Slot: slot}
	}
	if err := limiter.count(ctx, tx, config, lane, slot); err != nil {
		return time.Time{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return time.Time{}, 0, err
	}
	return slot, wait, nil
}

// reserveLocal reserves a key that is spaced in this node's memory.
func (limiter *Limiter) reserveLocal(ctx context.Context, state *keyState, config KeyConfig, lane string) (time.Time, time.Duration, error) {
	state.serial.Lock()
	defer state.serial.Unlock()
	now := limiter.now()
	state.mu.Lock()
	next, until, reason := state.next, state.until, state.reason
	state.mu.Unlock()
	if until.After(now) {
		return time.Time{}, 0, &ErrCooldown{Key: config.Key, Until: until, Reason: reason}
	}
	slot := now
	if next.After(slot) {
		slot = next
	}
	wait := slot.Sub(now)
	if pastDeadline(ctx, wait) {
		return time.Time{}, 0, &ErrDeadline{Key: config.Key, Slot: slot}
	}
	switch {
	case len(config.Quotas) == 0:
	case limiter.postgres:
		state.mu.Lock()
		defer state.mu.Unlock()
		// config may hold only the selected quotas; keep what any quota of
		// the key still counts.
		oldest := state.config.oldest(slot)
		for key := range state.usage {
			if key.start < oldest {
				delete(state.usage, key)
			}
		}
		if denial := config.check(lane, slot, state.usage); denial != nil {
			return time.Time{}, 0, denial
		}
		for _, quota := range config.Quotas {
			state.usage[bucket{quota.Name, quota.bucketStart(slot), lane}]++
		}
		state.next = slot.Add(config.Interval)
		return slot, wait, nil
	default:
		tx, err := limiter.db.BeginTx(ctx, nil)
		if err != nil {
			return time.Time{}, 0, err
		}
		defer tx.Rollback()
		if err := limiter.count(ctx, tx, config, lane, slot); err != nil {
			return time.Time{}, 0, err
		}
		if err := tx.Commit(); err != nil {
			return time.Time{}, 0, err
		}
	}
	state.mu.Lock()
	state.next = slot.Add(config.Interval)
	state.mu.Unlock()
	return slot, wait, nil
}

// count checks the persisted windows as of slot and adds one request to each.
// The sum is read on every call, without the cache that PLT-129 permits.
func (limiter *Limiter) count(ctx context.Context, tx *sql.Tx, config KeyConfig, lane string, slot time.Time) error {
	if len(config.Quotas) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, store.Bind(limiter.postgres,
		"SELECT quota, bucket_start, lane, used FROM rate_limit_usage WHERE key = ? AND bucket_start >= ?"),
		config.Key, config.oldest(slot))
	if err != nil {
		return err
	}
	defer rows.Close()
	usage := map[bucket]int{}
	for rows.Next() {
		var key bucket
		var used int
		if err := rows.Scan(&key.quota, &key.start, &key.lane, &used); err != nil {
			return err
		}
		usage[key] = used
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if denial := config.check(lane, slot, usage); denial != nil {
		return denial
	}
	for _, quota := range config.Quotas {
		if _, err := tx.ExecContext(ctx, store.Bind(limiter.postgres, `
			INSERT INTO rate_limit_usage (key, quota, bucket_start, lane, used) VALUES (?, ?, ?, ?, 1)
			ON CONFLICT (key, quota, bucket_start, lane) DO UPDATE SET used = rate_limit_usage.used + 1`),
			config.Key, quota.Name, quota.bucketStart(slot), lane); err != nil {
			return err
		}
	}
	return nil
}

// Cooldown stops the key for the given time from now (PLT-131): after a 429 or
// 503 response, a Retry-After header or an area's "limit reached". It never
// shortens a running cooldown. A global key cools down on every node. It takes
// a duration so that PostgreSQL can apply its own clock (PLT-006).
func (limiter *Limiter) Cooldown(ctx context.Context, key string, length time.Duration, reason string) error {
	state, config, err := limiter.key(key)
	if err != nil {
		return err
	}
	if length <= 0 {
		return nil
	}
	if !limiter.inDatabase(config) {
		until := limiter.now().Add(length)
		state.mu.Lock()
		defer state.mu.Unlock()
		if until.After(state.until) {
			state.until, state.reason = until, reason
		}
		return nil
	}
	result, err := limiter.db.ExecContext(ctx, `
		UPDATE rate_limit_key SET
			cooldown_reason = CASE WHEN cooldown_until IS NULL OR cooldown_until < now() + $1::double precision * interval '1 second'
				THEN $2 ELSE cooldown_reason END,
			cooldown_until = greatest(cooldown_until, now() + $1::double precision * interval '1 second')
		WHERE key = $3`, length.Seconds(), reason, key)
	if err != nil {
		return fmt.Errorf("cool down rate key %q: %w", key, err)
	}
	rows, err := result.RowsAffected()
	if err == nil && rows != 1 {
		err = fmt.Errorf("%w: %q has no row", ErrUnknownKey, key)
	}
	return err
}

func (limiter *Limiter) cooling(ctx context.Context, state *keyState, config KeyConfig) error {
	if !limiter.inDatabase(config) {
		now := limiter.now()
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.until.After(now) {
			return &ErrCooldown{Key: config.Key, Until: state.until, Reason: state.reason}
		}
		return nil
	}
	var until time.Time
	var reason sql.NullString
	err := limiter.db.QueryRowContext(ctx,
		"SELECT cooldown_until, cooldown_reason FROM rate_limit_key WHERE key = $1 AND cooldown_until > now()",
		config.Key).Scan(&until, &reason)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	default:
		return &ErrCooldown{Key: config.Key, Until: until, Reason: reason.String}
	}
}

// Available reports how many more requests lane may make against the named
// quotas of key (all of them when none are named) and when the scarcest
// quota next frees capacity (ACQ-068). n is -1 when no quota limits the
// lane, and 0 while the key cools down, with resetAt the cooldown's end. It
// consumes nothing.
func (limiter *Limiter) Available(ctx context.Context, key, lane string, quotas ...string) (n int, resetAt time.Time, err error) {
	state, config, err := limiter.key(key)
	if err != nil {
		return 0, time.Time{}, err
	}
	if len(quotas) > 0 {
		// config shares its slices with the registered key: copy, never
		// filter in place.
		var selected []Quota
		for _, quota := range config.Quotas {
			if slices.Contains(quotas, quota.Name) {
				selected = append(selected, quota)
			}
		}
		config.Quotas = selected
	}
	if !config.hasLane(lane) {
		return 0, time.Time{}, fmt.Errorf("rate key %q has no lane %q", key, lane)
	}
	var cooling *ErrCooldown
	if err := limiter.cooling(ctx, state, config); errors.As(err, &cooling) {
		return 0, cooling.Until, nil
	} else if err != nil {
		return 0, time.Time{}, err
	}
	now := limiter.now()
	if limiter.postgres {
		if err := limiter.db.QueryRowContext(ctx, "SELECT now()").Scan(&now); err != nil {
			return 0, time.Time{}, err
		}
	}
	if limiter.postgres && config.Scope == PerNode {
		state.mu.Lock()
		usage := maps.Clone(state.usage)
		state.mu.Unlock()
		n, resetAt = config.available(lane, now, usage)
		return n, resetAt, nil
	}
	return readAvailable(ctx, limiter.db, limiter.postgres, config, lane, now)
}

// GlobalAvailableTx reads shared quota usage inside the caller's transaction.
// The caller supplies the current configuration, so no registration write
// or nested connection is needed.
func GlobalAvailableTx(ctx context.Context, tx *sql.Tx, postgres bool, config KeyConfig, lane string, now time.Time) (int, time.Time, error) {
	if postgres {
		if err := tx.QueryRowContext(ctx, "SELECT now()").Scan(&now); err != nil {
			return 0, time.Time{}, err
		}
	}
	return readAvailable(ctx, tx, postgres, config, lane, now)
}

func readAvailable(ctx context.Context, query interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, postgres bool, config KeyConfig, lane string, now time.Time) (int, time.Time, error) {
	usage := map[bucket]int{}
	if len(config.Quotas) > 0 {
		rows, err := query.QueryContext(ctx, store.Bind(postgres,
			"SELECT quota, bucket_start, lane, used FROM rate_limit_usage WHERE key = ? AND bucket_start >= ?"),
			config.Key, config.oldest(now))
		if err != nil {
			return 0, time.Time{}, err
		}
		defer rows.Close()
		for rows.Next() {
			var key bucket
			var used int
			if err := rows.Scan(&key.quota, &key.start, &key.lane, &used); err != nil {
				return 0, time.Time{}, err
			}
			usage[key] = used
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return 0, time.Time{}, err
		}
	}
	n, resetAt := config.available(lane, now, usage)
	return n, resetAt, nil
}

// DeleteKey removes a key with its usage and forgets it on this node, for an
// owner that is deleted. Other nodes drop their in-memory state when they
// next register the key or restart.
func (limiter *Limiter) DeleteKey(ctx context.Context, key string) error {
	for _, statement := range []string{"DELETE FROM rate_limit_usage WHERE key = ?", "DELETE FROM rate_limit_key WHERE key = ?"} {
		if _, err := limiter.db.ExecContext(ctx, store.Bind(limiter.postgres, statement), key); err != nil {
			return fmt.Errorf("delete rate key %q: %w", key, err)
		}
	}
	limiter.mu.Lock()
	delete(limiter.keys, key)
	limiter.mu.Unlock()
	return nil
}

// Prune deletes persisted usage buckets whose longest window ended before the
// given time, for the housekeeper (PLT-108). Pass the zero time for now. It
// covers every stored key, including ones this node has not registered.
// In-memory buckets are dropped as keys are used.
func (limiter *Limiter) Prune(ctx context.Context, before time.Time) (int64, error) {
	if before.IsZero() {
		before = limiter.now()
		if limiter.postgres {
			if err := limiter.db.QueryRowContext(ctx, "SELECT now()").Scan(&before); err != nil {
				return 0, err
			}
		}
	}
	spans, err := limiter.storedSpans(ctx)
	if err != nil {
		return 0, err
	}
	var deleted int64
	for key, span := range spans {
		result, err := limiter.db.ExecContext(ctx, store.Bind(limiter.postgres,
			"DELETE FROM rate_limit_usage WHERE key = ? AND bucket_start < ?"), key, before.Add(-span).Unix())
		if err != nil {
			return deleted, err
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return deleted, err
		}
		deleted += rows
	}
	return deleted, nil
}

// storedSpans reads how long each stored key's buckets can count.
func (limiter *Limiter) storedSpans(ctx context.Context) (map[string]time.Duration, error) {
	rows, err := limiter.db.QueryContext(ctx, "SELECT key, quotas FROM rate_limit_key")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	spans := map[string]time.Duration{}
	for rows.Next() {
		var key string
		var data []byte
		if err := rows.Scan(&key, &data); err != nil {
			return nil, err
		}
		var quotas []storedQuota
		if err := json.Unmarshal(data, &quotas); err != nil {
			return nil, fmt.Errorf("read quotas of rate key %q: %w", key, err)
		}
		spans[key] = 0
		for _, stored := range quotas {
			quota := Quota{Window: time.Duration(stored.WindowS) * time.Second}
			if stored.ResetAtS != nil {
				quota.Reset = &DailyReset{}
			}
			spans[key] = max(spans[key], quota.span())
		}
	}
	return spans, errors.Join(rows.Err(), rows.Close())
}
