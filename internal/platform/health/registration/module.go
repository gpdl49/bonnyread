// Package registration binds the health service to the platform registrar.
package registration

import (
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
)

// Module contributes health checks and the jobs that run and prune them.
type Module struct {
	checks  func(func(string, []byte) time.Duration) []health.Check
	service func() *health.Service
}

func New(checks func(func(string, []byte) time.Duration) []health.Check, service func() *health.Service) *Module {
	return &Module{checks: checks, service: service}
}

func (*Module) Name() string { return "health" }

func (m *Module) Register(r *registry.Registrar) error {
	for _, check := range m.checks(r.JobTimeout) {
		if err := r.Health(check); err != nil {
			return err
		}
	}
	kind := health.ScheduleKind()
	return errors.Join(
		registry.Job(r, health.RunWorker(m.service), registry.JobOptions{Schedule: &kind}),
		registry.Job(r, health.PruneWorker(m.service), registry.JobOptions{}),
	)
}
