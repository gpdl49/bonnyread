package registry

import (
	"context"
	"fmt"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func (r *Registrar) Health(check health.Check) error {
	if _, err := r.add("health check", check.ID()); err != nil {
		return err
	}
	r.checks = append(r.checks, check)
	return nil
}

func (r *Registrar) HealthChecks() []health.Check { return slices.Clone(r.checks) }

func (r *Registrar) Housekeeper(task housekeeping.Task) error {
	if _, err := r.add("housekeeper", task.Name); err != nil {
		return err
	}
	r.tasks = append(r.tasks, task)
	return nil
}

func (r *Registrar) BindHousekeepers(target *housekeeping.Registry) error {
	if err := r.Ready(); err != nil {
		return err
	}
	for _, task := range r.tasks {
		if err := target.Register(task); err != nil {
			return fmt.Errorf("%s: %w", r.seen[[2]string{"housekeeper", task.Name}], err)
		}
	}
	return nil
}

// Event records an event that can be routed through the durable notify hook.
func (r *Registrar) Event(event contract.EventType) error {
	if _, err := r.add("event", event.ID); err != nil {
		return err
	}
	r.events[event.ID] = event
	return nil
}

func (r *Registrar) LookupEvent(id string) (contract.EventType, bool) {
	event, ok := r.events[id]
	return event, ok
}

type ReconcileFunc func(context.Context, *store.Tx) error

func (r *Registrar) ScheduleFamily(prefix, kind string, run ReconcileFunc) error {
	if err := r.addScheduleFamily(prefix, kind, run != nil); err != nil {
		return err
	}
	r.reconcile = append(r.reconcile, run)
	return nil
}

func (r *Registrar) BootScheduleFamily(prefix, kind string, run func(context.Context) error) error {
	if err := r.addScheduleFamily(prefix, kind, run != nil); err != nil {
		return err
	}
	r.reconcileBoot = append(r.reconcileBoot, run)
	return nil
}

func (r *Registrar) addScheduleFamily(prefix, kind string, hasReconciler bool) error {
	e, err := r.add("schedule family", prefix)
	if err != nil {
		return err
	}
	if !hasReconciler {
		return r.fail(fmt.Errorf("%s: missing reconciler", e))
	}
	r.families = append(r.families, scheduleFamily{entry: e, kind: kind})
	return nil
}

type scheduleFamily struct {
	entry
	kind string
}

func (r *Registrar) ReconcileBootSchedules(ctx context.Context) error {
	for _, reconcile := range r.reconcileBoot {
		if err := reconcile(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (r *Registrar) ReconcileSchedules(ctx context.Context, tx *store.Tx) error {
	for _, reconcile := range r.reconcile {
		if err := reconcile(ctx, tx); err != nil {
			return err
		}
	}
	return nil
}
