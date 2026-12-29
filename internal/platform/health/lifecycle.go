package health

import (
	"context"
	"fmt"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/schedule"
)

// triggerPoll is how often the health service reads new durable events.
// The 5-second trigger debounce dominates the delay a check sees.
const triggerPoll = time.Second

// Start runs the trigger watcher until Stop or ctx ends.
func (service *Service) Start(ctx context.Context) {
	if service.stop != nil {
		return
	}
	ctx, service.stop = context.WithCancel(ctx)
	service.done = make(chan struct{})
	go func() {
		defer close(service.done)
		_ = service.WatchEvents(ctx, triggerPoll)
	}()
}

func (service *Service) Stop() {
	if service.stop != nil {
		service.stop()
		<-service.done
	}
}

// Done closes when the trigger watcher ends.
func (service *Service) Done() <-chan struct{} { return service.done }

func ScheduleKind() schedule.Kind {
	return schedule.Kind{Name: RunKind, UniqueOpts: RunUnique()}
}

// ReconcileSchedules runs each health check at its interval, and at boot.
func (service *Service) ReconcileSchedules(ctx context.Context, scheduler *schedule.Scheduler) error {
	var checks []CheckSchedule
	if service != nil {
		checks = service.Schedules()
	}
	keep := make([]string, 0, len(checks))
	for _, check := range checks {
		key := "health:" + check.CheckID
		keep = append(keep, key)
		if err := scheduler.EnsureSystem(ctx, schedule.Def{Key: key, Kind: RunKind,
			Args: RunArgs{CheckID: check.CheckID}, SpecKind: schedule.Interval, Spec: check.Interval.String(),
			Overlap: schedule.Skip, RunOnStart: true}); err != nil {
			return fmt.Errorf("health schedule %s: %w", check.CheckID, err)
		}
	}
	return scheduler.PruneSystem(ctx, "health:", keep)
}
