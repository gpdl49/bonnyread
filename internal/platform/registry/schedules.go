package registry

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/platform/schedule"
)

// BootSchedule describes a family with its own reconciliation transactions.
type BootSchedule struct {
	Prefix, Kind string
	Reconcile    func(context.Context) error
}

// ScheduleFamily describes a family reconciled in the shared transaction.
type ScheduleFamily struct {
	Prefix, Kind string
	Reconcile    ReconcileFunc
}

// ScheduleModule contributes fixed definitions and ordered boot reconcilers.
type ScheduleModule struct {
	defs     []schedule.Def
	boot     BootSchedule
	families []ScheduleFamily
}

func NewScheduleModule(defs []schedule.Def, boot BootSchedule, families ...ScheduleFamily) *ScheduleModule {
	return &ScheduleModule{defs: defs, boot: boot, families: families}
}

func (*ScheduleModule) Name() string { return "schedules" }

func (m *ScheduleModule) Register(r *Registrar) error {
	for _, def := range m.defs {
		if err := r.Schedule(def); err != nil {
			return err
		}
	}
	err := r.BootScheduleFamily(m.boot.Prefix, m.boot.Kind, m.boot.Reconcile)
	for _, family := range m.families {
		err = errors.Join(err, r.ScheduleFamily(family.Prefix, family.Kind, family.Reconcile))
	}
	return err
}
