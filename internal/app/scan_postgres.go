package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/gpdl49/bonnyread/internal/store"
)

func (app *App) runPostgresWatchers(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	service := app.scans
	rootsChanged := make(chan struct{}, 1)
	listenerDone := make(chan struct{})
	go func() {
		defer close(listenerDone)
		app.store.ListenWatchers(ctx, func(channel string) {
			switch channel {
			case store.WatchRootsChannel:
				select {
				case rootsChanged <- struct{}{}:
				default:
				}
			case store.WatchLeaseChannel:
				service.leases.Wake()
			}
		})
	}()

	defer func() {
		<-listenerDone
		leave, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := service.leases.Leave(leave); err != nil {
			slog.Warn("Could not deregister watcher node", "error", err)
		}
	}()
	heartbeat := func() {
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := service.leases.Heartbeat(call); err != nil && ctx.Err() == nil {
			slog.Warn("Could not refresh watcher node heartbeat", "error", err)
		}
	}
	refresh := func() {
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := app.syncWatchers(call); err != nil && ctx.Err() == nil {
			slog.Warn("Could not refresh library watchers", "error", err)
		}
	}
	heartbeat()
	refresh()
	heartbeats := time.NewTicker(5 * time.Second)
	defer heartbeats.Stop()
	poll := time.NewTicker(scanScheduleInterval)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeats.C:
			heartbeat()
		case <-rootsChanged:
			refresh()
		case <-poll.C:
			refresh()
		}
	}
}
