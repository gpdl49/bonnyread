// Package schedule is the platform scheduler (PLT-046–054): schedule rows
// that every worker node's loop claims and turns into River jobs, with
// interval, cron and manual specs, deterministic jitter, overlap policies,
// run-now and per-node schedules.
package schedule

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	entschedule "github.com/gpdl49/bonnyread/internal/platform/store/ent/schedule"
)

// Loop defaults (PLT-047).
const (
	DefaultBatch    = 50
	DefaultMaxSleep = 30 * time.Second
)

// River priorities of the platform's priority classes (PLT-031).
const (
	PriorityInteractive = 1
	PriorityHigh        = 2
	PriorityNormal      = 3
	PriorityBackground  = 4
)

// Kind is a job kind that schedules may enqueue, with its bounds (PLT-053).
type Kind struct {
	Name     string
	Queue    string // default river.QueueDefault
	Priority int    // default PriorityNormal
	// MinInterval is the smallest period an interval or cron spec may have.
	MinInterval time.Duration
	// RescheduleOnManualRun moves next_run_at when a user runs the
	// schedule now (PLT-052).
	RescheduleOnManualRun bool
	// MaxAttempts and UniqueOpts carry the kind's River insert options,
	// which the scheduler's raw args would otherwise drop. UniqueOpts
	// dedupes against jobs of the kind inserted outside the scheduler.
	MaxAttempts int
	UniqueOpts  river.UniqueOpts
}

// Def describes a schedule.
type Def struct {
	Key       string
	Kind      string
	Args      any
	SpecKind  SpecKind
	Spec      string
	TZ        string
	JitterPct int
	Overlap   Overlap
	Disabled  bool
	// OwnerType and OwnerID tie a per-entity schedule to its owner (PLT-046).
	OwnerType, OwnerID string
	// NodeID makes a per-node schedule whose jobs go to that node's queue
	// (PLT-054).
	NodeID string
	// RunOnStart makes EnsureSystem pull an enabled schedule's next run to
	// now at every boot, as the River periodic jobs it replaces did.
	RunOnStart bool
}

// Scheduler is one node's view of the schedule table.
type Scheduler struct {
	Store *store.Store
	// Node is this node's ID. The loop enqueues shared schedules and this
	// node's per-node schedules.
	Node string
	// NodeQueue maps a node ID to its node-affine River queue.
	NodeQueue func(node string) string
	// DefaultTZ is the server time-zone setting for cron specs.
	DefaultTZ string
	Batch     int
	MaxSleep  time.Duration

	stop context.CancelFunc
	done chan struct{}

	mu    sync.RWMutex
	kinds map[string]Kind
}

// RegisterKind declares a job kind that schedules may enqueue. A node only
// claims schedules of kinds it registered (ARC-052).
func (s *Scheduler) RegisterKind(kind Kind) error {
	if kind.Name == "" {
		return errors.New("schedule kind needs a name")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kinds == nil {
		s.kinds = map[string]Kind{}
	}
	if _, ok := s.kinds[kind.Name]; ok {
		return fmt.Errorf("schedule kind %q registered twice", kind.Name)
	}
	if kind.Queue == "" {
		kind.Queue = river.QueueDefault
	}
	if kind.Priority == 0 {
		kind.Priority = PriorityNormal
	}
	s.kinds[kind.Name] = kind
	return nil
}

func (s *Scheduler) kind(name string) (Kind, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	kind, ok := s.kinds[name]
	return kind, ok
}

func (s *Scheduler) kindNames() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := make([]string, 0, len(s.kinds))
	for name := range s.kinds {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// Validate checks a definition against its kind's bounds (PLT-053).
func (s *Scheduler) Validate(def Def) (Spec, error) {
	invalid := func(format string, args ...any) (Spec, error) {
		return Spec{}, fmt.Errorf("%w %q: %s", ErrInvalid, def.Key, fmt.Sprintf(format, args...))
	}
	if def.Key == "" || len(def.Key) > 255 {
		return invalid("key must have 1 to 255 bytes")
	}
	kind, ok := s.kind(def.Kind)
	if !ok {
		return invalid("job kind %q is not registered", def.Kind)
	}
	if def.JitterPct < 0 || def.JitterPct > 100 {
		return invalid("jitter must be 0 to 100 percent")
	}
	if def.Overlap != "" && def.Overlap != Skip && def.Overlap != QueueOne {
		return invalid("unknown overlap %q", def.Overlap)
	}
	spec, err := ParseSpec(def.SpecKind, def.Spec, def.TZ, s.DefaultTZ)
	if err != nil {
		return invalid("%v", err)
	}
	if kind.MinInterval > 0 && spec.Kind != Manual {
		if period := spec.period(time.Now()); period < kind.MinInterval {
			return invalid("period %s is below the minimum %s for %s", period, kind.MinInterval, kind.Name)
		}
	}
	return spec, nil
}

func encodeArgs(args any) ([]byte, error) {
	if args == nil {
		return []byte("{}"), nil
	}
	if raw, ok := args.(json.RawMessage); ok {
		return raw, nil
	}
	return json.Marshal(args)
}

// dbNow is the database clock (PLT-006).
func dbNow(ctx context.Context, tx *store.Tx) (time.Time, error) {
	var ms int64
	query := "SELECT CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER)"
	if tx.IsPostgres() {
		query = "SELECT floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint"
	}
	err := tx.SQL.QueryRowContext(ctx, query).Scan(&ms)
	return time.UnixMilli(ms), err
}

func ring(ctx context.Context, tx *store.Tx) error {
	if !tx.IsPostgres() {
		return nil
	}
	_, err := tx.SQL.ExecContext(ctx, "SELECT pg_notify($1, current_schema())", store.SchedulerChannel)
	return err
}

// Put creates or replaces a per-entity or per-node schedule in the caller's
// transaction, so it commits with its owner (PLT-046). A replaced schedule
// keeps its next run unless its spec changed.
func (s *Scheduler) Put(ctx context.Context, tx *store.Tx, def Def) error {
	return s.put(ctx, tx, def, false)
}

// EnsureSystem upserts a system schedule at boot. It never overwrites a
// user's override or moves an existing next run (PLT-046).
func (s *Scheduler) EnsureSystem(ctx context.Context, def Def) error {
	return s.Store.Transact(ctx, func(tx *store.Tx) error { return s.put(ctx, tx, def, true) })
}

func (s *Scheduler) put(ctx context.Context, tx *store.Tx, def Def, system bool) error {
	spec, err := s.Validate(def)
	if err != nil {
		return err
	}
	args, err := encodeArgs(def.Args)
	if err != nil {
		return err
	}
	overlap := def.Overlap
	if overlap == "" {
		overlap = Skip
	}
	now, err := dbNow(ctx, tx)
	if err != nil {
		return err
	}
	next := int64(0)
	if at, ok := spec.Next(now, def.Key, def.JitterPct); ok {
		next = at.UnixMilli()
	}
	current, err := tx.Catalog.Schedule.Get(ctx, def.Key)
	switch {
	case ent.IsNotFound(err):
		if system && def.RunOnStart && next != 0 {
			next = now.UnixMilli()
		}
		err = tx.Catalog.Schedule.Create().SetID(def.Key).SetJobKind(def.Kind).SetArgs(args).
			SetSpecKind(entschedule.SpecKind(def.SpecKind)).SetSpec(def.Spec).SetTz(def.TZ).SetJitterPct(def.JitterPct).
			SetEnabled(!def.Disabled).SetNextRunAtMs(next).SetOwnerType(def.OwnerType).SetOwnerID(def.OwnerID).
			SetNodeID(def.NodeID).SetOverlap(entschedule.Overlap(overlap)).SetSystem(system).Exec(ctx)
	case err != nil:
		return err
	default:
		update := current.Update().SetJobKind(def.Kind).SetArgs(args).SetOwnerType(def.OwnerType).
			SetOwnerID(def.OwnerID).SetNodeID(def.NodeID).SetOverlap(entschedule.Overlap(overlap)).SetSystem(system)
		if !(system && current.Overridden) {
			changed := string(current.SpecKind) != string(def.SpecKind) || current.Spec != def.Spec ||
				current.Tz != def.TZ || current.JitterPct != def.JitterPct
			update.SetSpecKind(entschedule.SpecKind(def.SpecKind)).SetSpec(def.Spec).SetTz(def.TZ).
				SetJitterPct(def.JitterPct).SetEnabled(!def.Disabled)
			if changed && !system || current.NextRunAtMs == 0 && next != 0 || next == 0 {
				update.SetNextRunAtMs(next)
			}
			if system && def.RunOnStart && next != 0 {
				update.SetNextRunAtMs(now.UnixMilli())
			}
		}
		err = update.Exec(ctx)
	}
	if err != nil {
		return err
	}
	return ring(ctx, tx)
}

// Override changes a system schedule's spec on a user's behalf and keeps it
// across boots (PLT-046).
func (s *Scheduler) Override(ctx context.Context, key string, kind SpecKind, spec, tz string, enabled bool) error {
	return s.Store.Transact(ctx, func(tx *store.Tx) error {
		current, err := tx.Catalog.Schedule.Get(ctx, key)
		if err != nil {
			return err
		}
		def := Def{Key: key, Kind: current.JobKind, SpecKind: kind, Spec: spec, TZ: tz, JitterPct: current.JitterPct}
		parsed, err := s.Validate(def)
		if err != nil {
			return err
		}
		now, err := dbNow(ctx, tx)
		if err != nil {
			return err
		}
		next := int64(0)
		if at, ok := parsed.Next(now, key, current.JitterPct); ok {
			next = at.UnixMilli()
		}
		if err := current.Update().SetSpecKind(entschedule.SpecKind(kind)).SetSpec(spec).SetTz(tz).SetEnabled(enabled).
			SetNextRunAtMs(next).SetOverridden(current.System).Exec(ctx); err != nil {
			return err
		}
		return ring(ctx, tx)
	})
}

// Delete removes a schedule in the caller's transaction.
func (s *Scheduler) Delete(ctx context.Context, tx *store.Tx, key string) error {
	_, err := tx.Catalog.Schedule.Delete().Where(entschedule.IDEQ(key)).Exec(ctx)
	return err
}

// DeleteOwner removes an owner's schedules with it (PLT-046).
func (s *Scheduler) DeleteOwner(ctx context.Context, tx *store.Tx, ownerType, ownerID string) error {
	_, err := tx.Catalog.Schedule.Delete().Where(entschedule.OwnerTypeEQ(ownerType), entschedule.OwnerIDEQ(ownerID)).Exec(ctx)
	return err
}

// PruneSystem deletes system schedules whose key starts with prefix and is
// not in keep, such as those of checks a newer build no longer has.
func (s *Scheduler) PruneSystem(ctx context.Context, prefix string, keep []string) error {
	return s.Store.Transact(ctx, func(tx *store.Tx) error {
		where := []predicate.Schedule{entschedule.System(true), entsql.FieldHasPrefix(entschedule.FieldID, prefix)}
		if len(keep) > 0 {
			where = append(where, entschedule.IDNotIn(keep...))
		}
		_, err := tx.Catalog.Schedule.Delete().Where(where...).Exec(ctx)
		return err
	})
}

// DeleteNodeSchedules removes this node's per-node schedules on a clean
// shutdown (PLT-026 step 5, PLT-054).
func (s *Scheduler) DeleteNodeSchedules(ctx context.Context) error {
	return s.Store.Transact(ctx, func(tx *store.Tx) error {
		_, err := tx.Catalog.Schedule.Delete().Where(entschedule.NodeIDEQ(s.Node)).Exec(ctx)
		return err
	})
}

// PruneNodeSchedules deletes per-node schedules of nodes that have not been
// live for a day, including nodes whose row is gone (PLT-054, PLT-108).
func PruneNodeSchedules(ctx context.Context, tx *store.Tx, age time.Duration) (int, error) {
	now := "CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER)"
	if tx.IsPostgres() {
		now = "floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint"
	}
	result, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), `DELETE FROM schedules WHERE node_id <> ''
		AND NOT EXISTS (SELECT 1 FROM nodes WHERE nodes.id = schedules.node_id AND nodes.heartbeat_at_ms >= `+now+` - ?)`),
		age.Milliseconds())
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	return int(n), err
}

// RunNow enqueues the schedule's job at interactive priority. It does not
// move the next run unless the kind sets RescheduleOnManualRun (PLT-052).
// It returns the River job ID, or zero when the overlap policy kept an
// existing job.
func (s *Scheduler) RunNow(ctx context.Context, key string) (int64, error) {
	return s.RunNowPriority(ctx, key, PriorityInteractive)
}

// RunNowPriority is RunNow at another River priority, such as a catch-up run
// at PriorityHigh.
func (s *Scheduler) RunNowPriority(ctx context.Context, key string, priority int) (int64, error) {
	var id int64
	err := s.Store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.Schedule.Get(ctx, key)
		if err != nil {
			return err
		}
		kind, ok := s.kind(row.JobKind)
		if !ok {
			return fmt.Errorf("%w %q: job kind %q is not registered on this node", ErrInvalid, key, row.JobKind)
		}
		now, err := dbNow(ctx, tx)
		if err != nil {
			return err
		}
		if id, err = s.enqueue(ctx, tx, row, kind, priority, now); err != nil {
			return err
		}
		if kind.RescheduleOnManualRun {
			spec, err := ParseSpec(SpecKind(row.SpecKind), row.Spec, row.Tz, s.DefaultTZ)
			if err != nil {
				return err
			}
			if at, ok := spec.Next(now, row.ID, row.JitterPct); ok {
				return tx.Catalog.Schedule.UpdateOneID(row.ID).SetNextRunAtMs(at.UnixMilli()).Exec(ctx)
			}
		}
		return nil
	})
	return id, err
}

// rawArgs inserts a schedule's stored arguments under its job kind.
type rawArgs struct {
	kind string
	args json.RawMessage
}

func (a rawArgs) Kind() string                 { return a.kind }
func (a rawArgs) MarshalJSON() ([]byte, error) { return a.args, nil }

var (
	pendingStates = []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending,
		rivertype.JobStateRetryable, rivertype.JobStateScheduled}
	runningStates = []rivertype.JobState{rivertype.JobStateRunning}
)

// enqueue inserts the schedule's job unless the overlap policy blocks it:
// skip blocks while the last job is pending or running, queue_one while it
// is pending (PLT-049). The last job ID plays the role of the dedupe key
// sched:<id>, because the scheduler and run-now are the only writers.
func (s *Scheduler) enqueue(ctx context.Context, tx *store.Tx, row *ent.Schedule, kind Kind, priority int, now time.Time) (int64, error) {
	if row.LastJobID != nil {
		last, err := s.Store.Queue.JobGetTx(ctx, tx.SQL, *row.LastJobID)
		switch {
		case errors.Is(err, rivertype.ErrNotFound):
		case err != nil:
			return 0, err
		default:
			blocking := pendingStates
			if Overlap(row.Overlap) == Skip {
				blocking = append(slices.Clone(pendingStates), runningStates...)
			}
			if slices.Contains(blocking, last.State) {
				if priority < last.Priority && slices.Contains(pendingStates, last.State) {
					// Promote a pending job for a manual run rather than
					// queueing a duplicate (PLT-030).
					if _, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(),
						"UPDATE river_job SET priority = ? WHERE id = ?"), priority, last.ID); err != nil {
						return 0, err
					}
				}
				return 0, nil
			}
		}
	}
	queue := kind.Queue
	if row.NodeID != "" && s.NodeQueue != nil {
		queue = s.NodeQueue(row.NodeID)
	}
	inserted, err := s.Store.Queue.InsertTx(ctx, tx.SQL, rawArgs{kind: row.JobKind, args: json.RawMessage(row.Args)},
		&river.InsertOpts{Queue: queue, Priority: priority, MaxAttempts: kind.MaxAttempts, UniqueOpts: kind.UniqueOpts, Metadata: []byte(`{"schedule":` + quote(row.ID) + `}`)})
	if err != nil {
		return 0, err
	}
	if err := tx.Catalog.Schedule.UpdateOneID(row.ID).SetLastJobID(inserted.Job.ID).
		SetLastEnqueuedAtMs(now.UnixMilli()).Exec(ctx); err != nil {
		return 0, err
	}
	return inserted.Job.ID, nil
}

func quote(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

// Dispatch claims up to Batch due schedules and enqueues their jobs, one
// transaction per row (PLT-047). It returns how many rows it advanced.
func (s *Scheduler) Dispatch(ctx context.Context) (int, error) {
	batch := s.Batch
	if batch <= 0 {
		batch = DefaultBatch
	}
	kinds := s.kindNames()
	if len(kinds) == 0 {
		return 0, nil
	}
	advanced := 0
	for advanced < batch {
		claimed := false
		err := s.Store.Transact(ctx, func(tx *store.Tx) error {
			row, err := s.claim(ctx, tx, kinds)
			if err != nil || row == nil {
				return err
			}
			claimed = true
			now, err := dbNow(ctx, tx)
			if err != nil {
				return err
			}
			kind, _ := s.kind(row.JobKind)
			if _, err := s.enqueue(ctx, tx, row, kind, kind.Priority, now); err != nil {
				return err
			}
			next := int64(0)
			spec, err := ParseSpec(SpecKind(row.SpecKind), row.Spec, row.Tz, s.DefaultTZ)
			if err == nil {
				if at, ok := spec.Next(now, row.ID, row.JitterPct); ok {
					next = at.UnixMilli()
				}
			} else {
				slog.WarnContext(ctx, "Disabling schedule with an invalid spec", "schedule", row.ID, "error", err)
			}
			update := tx.Catalog.Schedule.UpdateOneID(row.ID).SetNextRunAtMs(next)
			if next == 0 {
				update.SetEnabled(false)
			}
			return update.Exec(ctx)
		})
		if err != nil {
			return advanced, err
		}
		if !claimed {
			return advanced, nil
		}
		advanced++
	}
	return advanced, nil
}

// claim locks the earliest due schedule this node may enqueue. On PostgreSQL
// rows another node is enqueueing are skipped.
func (s *Scheduler) claim(ctx context.Context, tx *store.Tx, kinds []string) (*ent.Schedule, error) {
	now := "CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER)"
	lock := ""
	if tx.IsPostgres() {
		now = "floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint"
		lock = " FOR UPDATE SKIP LOCKED"
	}
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(kinds)), ", ")
	args := []any{s.Node}
	for _, kind := range kinds {
		args = append(args, kind)
	}
	var id string
	err := tx.SQL.QueryRowContext(ctx, store.Bind(tx.IsPostgres(), `SELECT id FROM schedules
		WHERE enabled AND spec_kind <> 'manual' AND next_run_at_ms <= `+now+`
			AND (node_id = '' OR node_id = ?) AND job_kind IN (`+marks+`)
		ORDER BY next_run_at_ms, id LIMIT 1`+lock), args...).Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return tx.Catalog.Schedule.Get(ctx, id)
}

// untilNext is the time until the earliest schedule this node may enqueue
// becomes due, capped at MaxSleep.
func (s *Scheduler) untilNext(ctx context.Context, kinds []string) time.Duration {
	limit := s.MaxSleep
	if limit <= 0 {
		limit = DefaultMaxSleep
	}
	if len(kinds) == 0 {
		return limit
	}
	db := s.Store.State.DB
	postgres := store.IsPostgresDB(db)
	now := "CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER)"
	if postgres {
		now = "floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint"
	}
	args := []any{s.Node}
	for _, kind := range kinds {
		args = append(args, kind)
	}
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(kinds)), ", ")
	var wait *int64
	err := db.QueryRowContext(ctx, store.Bind(postgres, `SELECT min(next_run_at_ms) - `+now+` FROM schedules
		WHERE enabled AND spec_kind <> 'manual' AND (node_id = '' OR node_id = ?) AND job_kind IN (`+marks+`)`),
		args...).Scan(&wait)
	if err != nil || wait == nil {
		return limit
	}
	return max(min(time.Duration(*wait)*time.Millisecond, limit), 0)
}

// retryDelay spaces passes while due rows stay locked by a peer.
const retryDelay = time.Second

// Run is the scheduler loop of a worker node (PLT-047). It sleeps until the
// earliest next run, at most MaxSleep, and wakes early on bonnyread_sched.
// It opens a write transaction only when a schedule is due.
func (s *Scheduler) Run(ctx context.Context) {
	wake := make(chan struct{}, 1)
	listening := make(chan struct{})
	listenCtx, stop := context.WithCancel(ctx)
	go func() {
		defer close(listening)
		s.Store.Listen(listenCtx, func(string) {
			select {
			case wake <- struct{}{}:
			default:
			}
		}, store.SchedulerChannel)
	}()
	defer func() {
		stop()
		<-listening
	}()
	batch := s.Batch
	if batch <= 0 {
		batch = DefaultBatch
	}
	sleep := func(d time.Duration) {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-wake:
		case <-timer.C:
		}
	}
	for ctx.Err() == nil {
		if wait := s.untilNext(ctx, s.kindNames()); wait > 0 {
			sleep(wait)
			continue
		}
		n, err := s.Dispatch(ctx)
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "Scheduler pass failed", "error", err)
		}
		if n < batch {
			// The due rows left are locked by a peer, or the pass failed.
			if n == 0 || err != nil {
				sleep(retryDelay)
			}
		}
	}
}
