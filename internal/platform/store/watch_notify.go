package store

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
)

const (
	WatchRootsChannel = "bonnyread_watch_roots"
	WatchLeaseChannel = "bonnyread_lease"
	// SchedulerChannel wakes scheduler loops (PLT-047, PLT-073).
	SchedulerChannel = "bonnyread_sched"
)

// doorbellChannels are every Bonnyread NOTIFY channel (PLT-073). One session
// listens on all of them and fans notices out to subscribers.
var doorbellChannels = []string{EventsChannel, SchedulerChannel, WatchLeaseChannel, WatchRootsChannel}

// doorbells shares one PostgreSQL LISTEN session among subscribers while at
// least one is registered (PLT-003). Doorbells carry nothing that must be
// delivered: on every (re)connect each subscriber is woken on all of its
// channels so it rereads state it may have missed (PLT-073).
type doorbells struct {
	mu        sync.Mutex
	subs      map[*bellSubscriber]struct{}
	connected bool
	cancel    context.CancelFunc
	done      chan struct{}
}

type bellSubscriber struct {
	channels map[string]bool
	wake     func(channel string)
}

// ListenWatchers holds a PostgreSQL session for watcher wake-ups. After a
// reconnect, wake both paths to recover changes made while disconnected.
func (store *Store) ListenWatchers(ctx context.Context, wake func(channel string)) {
	store.Listen(ctx, wake, WatchRootsChannel, WatchLeaseChannel)
}

// Listen calls wake for each doorbell on the named channels until ctx ends.
// wake must not block. On SQLite doorbells are no-ops and Listen only waits.
func (store *Store) Listen(ctx context.Context, wake func(channel string), channels ...string) {
	if !store.IsPostgres() {
		<-ctx.Done()
		return
	}
	sub := &bellSubscriber{channels: map[string]bool{}, wake: wake}
	for _, channel := range channels {
		sub.channels[channel] = true
	}
	bells := &store.bells
	bells.mu.Lock()
	if bells.subs == nil {
		bells.subs = map[*bellSubscriber]struct{}{}
	}
	bells.subs[sub] = struct{}{}
	if bells.cancel == nil {
		loop, cancel := context.WithCancel(context.Background())
		bells.cancel, bells.done = cancel, make(chan struct{})
		go store.runDoorbells(loop, bells.done)
	}
	connected := bells.connected
	bells.mu.Unlock()
	if connected {
		for channel := range sub.channels {
			wake(channel)
		}
	}
	<-ctx.Done()
	bells.mu.Lock()
	delete(bells.subs, sub)
	var cancel context.CancelFunc
	var done chan struct{}
	if len(bells.subs) == 0 {
		cancel, done = bells.cancel, bells.done
		bells.cancel, bells.done = nil, nil
	}
	bells.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// ListenerSubscribed reports whether the doorbell session is connected and
// subscribed. It is false on SQLite.
func (store *Store) ListenerSubscribed() bool {
	store.bells.mu.Lock()
	defer store.bells.mu.Unlock()
	return store.bells.connected
}

func (store *Store) setListening(connected bool) {
	bells := &store.bells
	bells.mu.Lock()
	bells.connected = connected
	var subs []*bellSubscriber
	if connected {
		for sub := range bells.subs {
			subs = append(subs, sub)
		}
	}
	bells.mu.Unlock()
	for _, sub := range subs {
		for channel := range sub.channels {
			sub.wake(channel)
		}
	}
}

func (store *Store) ring(channel string) {
	bells := &store.bells
	bells.mu.Lock()
	var wake []func(string)
	for sub := range bells.subs {
		if sub.channels[channel] {
			wake = append(wake, sub.wake)
		}
	}
	bells.mu.Unlock()
	for _, fn := range wake {
		fn(channel)
	}
}

func (store *Store) runDoorbells(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		err := store.listenDoorbells(ctx)
		store.setListening(false)
		if ctx.Err() != nil {
			return
		}
		series.ListenReconnect()
		slog.Warn("PostgreSQL doorbell listener disconnected; polling continues", "error", err)
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (store *Store) listenDoorbells(ctx context.Context) error {
	conn, err := store.listenPool().Acquire(ctx)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// The pooled session must not retain LISTEN subscriptions.
		_ = conn.Hijack().Close(closeCtx)
	}()
	var schema string
	if err := conn.QueryRow(ctx, "SELECT current_schema()").Scan(&schema); err != nil {
		return err
	}
	for _, channel := range doorbellChannels {
		if _, err := conn.Exec(ctx, "LISTEN "+channel); err != nil {
			return err
		}
	}
	store.setListening(true)
	for {
		message, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return err
		}
		switch {
		case message.Payload == schema:
			store.ring(message.Channel)
		case message.Channel == EventsChannel:
			store.receiveEphemeral(schema, message.Payload)
		}
	}
}
