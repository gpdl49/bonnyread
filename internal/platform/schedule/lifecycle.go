package schedule

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// New prepares the scheduler for this node without starting its dispatch loop.
func New(db *store.Store, node string, nodeQueue func(string) string) *Scheduler {
	return &Scheduler{Store: db, Node: node, NodeQueue: nodeQueue}
}

// KindOf takes a kind's queue, attempts and uniqueness from its args'
// InsertOpts.
func KindOf(args river.JobArgs) Kind {
	kind := Kind{Name: args.Kind()}
	if withOpts, ok := args.(river.JobArgsWithInsertOpts); ok {
		opts := withOpts.InsertOpts()
		kind.Queue, kind.MaxAttempts, kind.UniqueOpts = opts.Queue, opts.MaxAttempts, opts.UniqueOpts
	}
	return kind
}

// EnsureStartup upserts the fixed definitions, then runs the boot and
// transactional reconcilers (PLT-046).
func (s *Scheduler) EnsureStartup(ctx context.Context, defs []Def, boot func(context.Context) error, reconcile func(context.Context, *store.Tx) error) error {
	for _, def := range defs {
		if err := s.EnsureSystem(ctx, def); err != nil {
			return fmt.Errorf("schedule %s: %w", def.Key, err)
		}
	}
	if err := boot(ctx); err != nil {
		return err
	}
	return s.Store.Transact(ctx, func(tx *store.Tx) error {
		return reconcile(ctx, tx)
	})
}

// Start runs the scheduler loop on a worker node (PLT-047).
func (s *Scheduler) Start(ctx context.Context) {
	if s == nil || s.stop != nil {
		return
	}
	ctx, s.stop = context.WithCancel(context.WithoutCancel(ctx))
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		s.Run(ctx)
	}()
}

// Stop stops the loop and removes this node's per-node schedules
// on a clean shutdown (PLT-026 step 5, PLT-054).
func (s *Scheduler) Stop(ctx context.Context, clean bool) {
	if !s.Started() {
		return
	}
	if err := s.Quiesce(ctx); err != nil {
		slog.Warn("Could not stop the scheduler", "error", err)
		return
	}
	if !clean {
		return
	}
	if err := s.DeleteNodeSchedules(ctx); err != nil {
		slog.Warn("Could not delete per-node schedules", "error", err)
	}
}

// Quiesce stops dispatch and waits for the last scheduler transaction.
func (s *Scheduler) Quiesce(ctx context.Context) error {
	if !s.Started() {
		return nil
	}
	s.stop()
	select {
	case <-s.done:
		s.stop, s.done = nil, nil
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Started reports whether the lifecycle owner has started the scheduler.
func (s *Scheduler) Started() bool { return s != nil && s.stop != nil }
