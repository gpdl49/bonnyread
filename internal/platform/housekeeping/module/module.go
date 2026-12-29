package module

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type Module struct {
	Service    *housekeeping.Service
	Store      *store.Store
	StateDir   string
	BackupKind string
	Now        func() time.Time
	Hooks      housekeeping.TaskHooks
}

func (Module) Name() string { return "housekeeping" }

func (module Module) Register(r *registry.Registrar) error {
	register := func(name string, timeout time.Duration, run func(context.Context) (housekeeping.Result, error)) error {
		return r.Housekeeper(housekeeping.Task{Name: name, Timeout: timeout, Run: run})
	}
	if err := housekeeping.RegisterTasks(register, module.Store, housekeeping.Retention{}, module.StateDir, module.BackupKind, module.Now, module.Hooks); err != nil {
		return err
	}
	kind := schedule.Kind{Name: housekeeping.ParentKind, Priority: schedule.PriorityBackground}
	return errors.Join(
		registry.Job(r, module.Service.ParentWorker(), registry.JobOptions{Schedule: &kind}),
		registry.Job(r, module.Service.TaskWorker(), registry.JobOptions{}),
	)
}
