package scanning

import (
	"context"
	"log/slog"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func (service *Service) runPostgresWatchers(ctx context.Context, done chan<- struct{}) {
	defer close(done)
	rootsChanged := make(chan struct{}, 1)
	listenerDone := make(chan struct{})
	go func() {
		defer close(listenerDone)
		service.store.ListenWatchers(ctx, func(channel string) {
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
			slog.Warn("Could not leave the watcher lease pool", "error", err)
		}
	}()
	refresh := func() {
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := service.SyncWatchers(call); err != nil && ctx.Err() == nil {
			slog.Warn("Could not refresh library watchers", "error", err)
		}
	}
	refresh()
	poll := time.NewTicker(ScheduleInterval)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-rootsChanged:
			refresh()
		case <-poll.C:
			refresh()
		}
	}
}
