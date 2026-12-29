package store

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// DefaultTailInterval is the change-log tailer's poll backstop (PLT-069).
const DefaultTailInterval = time.Second

// ChangeTailer is the node's single change-log reader (PLT-069). It wakes
// on the bonnyread_events doorbell and, independently, every Interval, reads
// newly deliverable rows and wakes local SSE streams and listeners. It also
// samples the change-log lag.
type ChangeTailer struct {
	Store    *Store
	Interval time.Duration
	// OnChanges receives each batch in delivery order, for cache
	// invalidation and similar node-local work. It must not block for long.
	OnChanges func([]ChangeRow)
	// OnLag receives the lag after each pass.
	OnLag func(time.Duration)

	stop context.CancelFunc
	done chan struct{}

	mu      sync.Mutex
	started bool
	cursor  ChangeCursor
	changed chan struct{}
	lag     time.Duration
}

// NewChangeTailer prepares the change-log reader for this node.
func NewChangeTailer(db *Store, onLag func(time.Duration), onChanges func([]ChangeRow)) *ChangeTailer {
	return &ChangeTailer{Store: db, OnLag: onLag, OnChanges: onChanges}
}

// Changed returns a channel that is closed when the tailer next reads new
// rows. Streams read their own rows after it closes.
func (t *ChangeTailer) Changed() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.changed == nil {
		t.changed = make(chan struct{})
	}
	return t.changed
}

// Lag is the last sampled change-log lag.
func (t *ChangeTailer) Lag() time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lag
}

// Cursor is the newest cursor the tailer has delivered.
func (t *ChangeTailer) Cursor() ChangeCursor {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cursor
}

// Run tails the change log until ctx ends. It starts at the newest
// deliverable row.
func (t *ChangeTailer) Run(ctx context.Context) error {
	_, newest, err := ChangeLogBounds(ctx, t.Store.State.DB)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.cursor, t.started = newest, true
	t.mu.Unlock()
	wake := make(chan struct{}, 1)
	listening := make(chan struct{})
	listenCtx, stopListening := context.WithCancel(ctx)
	go func() {
		defer close(listening)
		t.Store.Listen(listenCtx, func(string) {
			select {
			case wake <- struct{}{}:
			default:
			}
		}, EventsChannel)
	}()
	defer func() {
		stopListening()
		<-listening
	}()
	interval := t.Interval
	if interval <= 0 {
		interval = DefaultTailInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := t.Poll(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "Change-log tail failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
		case <-ticker.C:
		}
	}
}

// Poll reads every newly deliverable row once and samples the lag.
func (t *ChangeTailer) Poll(ctx context.Context) error {
	t.mu.Lock()
	if !t.started {
		t.mu.Unlock()
		_, newest, err := ChangeLogBounds(ctx, t.Store.State.DB)
		if err != nil {
			return err
		}
		t.mu.Lock()
		t.cursor, t.started = newest, true
	}
	cursor := t.cursor
	t.mu.Unlock()
	read := false
	for {
		rows, err := ReadChangeLog(ctx, t.Store.State.DB, cursor, 500)
		if err != nil {
			return err
		}
		if len(rows) > 0 {
			read = true
			cursor = rows[len(rows)-1].Cursor
			if t.OnChanges != nil {
				t.OnChanges(rows)
			}
		}
		if len(rows) < 500 {
			break
		}
	}
	lag, err := ChangeLogLag(ctx, t.Store.State.DB)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.cursor, t.lag = cursor, lag
	var changed chan struct{}
	if read {
		changed, t.changed = t.changed, nil
	}
	t.mu.Unlock()
	if changed != nil {
		close(changed)
	}
	if t.OnLag != nil {
		t.OnLag(lag)
	}
	return nil
}

// Started reports whether the lifecycle owner has started the service.
func (t *ChangeTailer) Started() bool { return t != nil && t.stop != nil }

// Start runs the node's change-log tailer (PLT-069).
func (t *ChangeTailer) Start(ctx context.Context) {
	if t == nil || t.stop != nil {
		return
	}
	ctx, t.stop = context.WithCancel(ctx)
	t.done = make(chan struct{})
	go func() {
		defer close(t.done)
		if err := t.Run(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("Change-log tailer stopped; event streams poll", "error", err)
		}
	}()
}

func (t *ChangeTailer) Stop() {
	if t != nil && t.stop != nil {
		t.stop()
		<-t.done
		t.stop, t.done = nil, nil
	}
}
