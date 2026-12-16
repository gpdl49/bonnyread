package libraryscan

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// WatchRoot is a root folder this node may watch.
type WatchRoot struct {
	ID   string
	Path string
}

// LeaseName is the watcher lease of a root (IMP-082, PLT-055).
func LeaseName(rootID string) string { return "watch:" + rootID }

// Supervisor runs one lease follower per watched root on this node. The
// node holding `watch:<root_id>` runs the root's Watcher; on taking the
// lease it calls Acquired, which schedules a light scan of the root
// (IMP-082). All callbacks receive the lease so their writes can be fenced.
type Supervisor struct {
	Leases *Leases
	Follow time.Duration
	// Debounce and MaxDelay configure each Watcher.
	Debounce, MaxDelay time.Duration
	Suppressor         *Suppressor
	Acquired           func(ctx context.Context, root WatchRoot, lease Lease)
	Released           func(root WatchRoot, lease Lease)
	Schedule           func(ctx context.Context, root WatchRoot, lease Lease, folders []string)
	Logger             *slog.Logger

	mu      sync.Mutex
	running map[string]*follower
}

type follower struct {
	root   WatchRoot
	cancel context.CancelFunc
	done   chan struct{}
}

// Sync starts followers for new roots and stops those for roots no longer
// listed or whose path changed.
func (s *Supervisor) Sync(ctx context.Context, roots []WatchRoot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running == nil {
		s.running = map[string]*follower{}
	}
	wanted := make(map[string]WatchRoot, len(roots))
	for _, root := range roots {
		wanted[root.ID] = root
	}
	for id, current := range s.running {
		if root, ok := wanted[id]; !ok || root.Path != current.root.Path {
			current.cancel()
			<-current.done
			delete(s.running, id)
		}
	}
	for _, root := range roots {
		if _, ok := s.running[root.ID]; ok {
			continue
		}
		followCtx, cancel := context.WithCancel(ctx)
		current := &follower{root: root, cancel: cancel, done: make(chan struct{})}
		s.running[root.ID] = current
		go func() {
			defer close(current.done)
			s.Leases.Hold(followCtx, LeaseName(root.ID), s.Follow, func(ctx context.Context, lease Lease) {
				s.watch(ctx, root, lease)
			})
		}()
	}
}

// Stop ends every follower and releases held leases.
func (s *Supervisor) Stop() {
	s.Sync(context.Background(), nil)
}

func (s *Supervisor) watch(ctx context.Context, root WatchRoot, lease Lease) {
	if s.Acquired != nil {
		s.Acquired(ctx, root, lease)
	}
	if s.Released != nil {
		defer s.Released(root, lease)
	}
	watcher := &Watcher{
		Root: root.Path, Debounce: s.Debounce, MaxDelay: s.MaxDelay, Logger: s.Logger,
		Schedule: func(ctx context.Context, folders []string) {
			if s.Schedule != nil {
				s.Schedule(ctx, root, lease, folders)
			}
		},
	}
	if s.Suppressor != nil {
		watcher.Suppressed = func(rel string) bool { return s.Suppressor.Suppressed(root.ID, rel) }
	}
	if err := watcher.Run(ctx); err != nil && ctx.Err() == nil {
		logger := s.Logger
		if logger == nil {
			logger = slog.Default()
		}
		logger.Warn("Library watcher stopped; periodic scans continue", "root", root.ID, "error", err)
		// Hold the lease without watching until the next attempt so the
		// root is not handed between nodes in a tight loop.
		sleep(ctx, max(s.Follow, DefaultLeaseFollow)*5)
	}
}
