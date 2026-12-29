package registry

import (
	"context"
	"fmt"
	"slices"

	"github.com/gpdl49/bonnyread/internal/health"
	"github.com/gpdl49/bonnyread/internal/housekeeping"
	"github.com/gpdl49/bonnyread/internal/notify/contract"
	"github.com/gpdl49/bonnyread/internal/store"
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

// Settings registers the existing typed reader and endpoint for a namespace.
// These descriptors are metadata for composition; requests keep their direct calls.
type SettingsDescriptor struct {
	Reader   any
	Endpoint any
}

func (r *Registrar) Settings(namespace string, descriptor SettingsDescriptor) error {
	e, err := r.add("settings", namespace)
	if err != nil {
		return err
	}
	if descriptor.Reader == nil || descriptor.Endpoint == nil {
		return r.fail(fmt.Errorf("%s: missing reader or endpoint", e))
	}
	r.settings[namespace] = descriptor
	return nil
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

// Provider records a factory already typed at the composition site. Consumers
// receive their concrete constructor dependencies directly.
func (r *Registrar) Provider(category, implementation string, factory any) error {
	key := category + "/" + implementation
	e, err := r.add("provider", key)
	if err != nil {
		return err
	}
	if category == "" || implementation == "" || factory == nil {
		return r.fail(fmt.Errorf("%s: missing category, implementation or factory", e))
	}
	r.providers[key] = factory
	return nil
}
