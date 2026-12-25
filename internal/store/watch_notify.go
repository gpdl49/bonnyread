package store

import (
	"context"
	"log/slog"
	"time"
)

const (
	WatchRootsChannel = "bonnyread_watch_roots"
	WatchLeaseChannel = "bonnyread_lease"
)

// ListenWatchers holds a PostgreSQL session for watcher wake-ups. After a
// reconnect, wake both paths to recover changes made while disconnected.
func (store *Store) ListenWatchers(ctx context.Context, wake func(channel string)) {
	for ctx.Err() == nil {
		err := store.listenWatchers(ctx, wake)
		if ctx.Err() != nil {
			return
		}
		slog.Warn("PostgreSQL watcher listener disconnected; polling continues", "error", err)
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
}

// ListenerSubscribed reports whether the PostgreSQL LISTEN connection is
// subscribed. It is false until ListenWatchers has subscribed, while it
// reconnects, and on SQLite.
func (store *Store) ListenerSubscribed() bool { return store.listening.Load() }

func (store *Store) listenWatchers(ctx context.Context, wake func(channel string)) error {
	conn, err := store.postgres.Acquire(ctx)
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
	if _, err := conn.Exec(ctx, "LISTEN "+WatchRootsChannel+"; LISTEN "+WatchLeaseChannel); err != nil {
		return err
	}
	store.listening.Store(true)
	defer store.listening.Store(false)
	wake(WatchRootsChannel)
	wake(WatchLeaseChannel)
	for {
		message, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return err
		}
		if message.Payload == schema {
			wake(message.Channel)
		}
	}
}
