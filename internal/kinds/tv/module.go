package tv

import (
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type Module struct {
	db    *store.Store
	packs func() *Packs
}

func NewModule(db *store.Store, packs func() *Packs) *Module {
	return &Module{db: db, packs: packs}
}

func (*Module) Name() string { return "tv" }

func (m *Module) Register(r *registry.Registrar) error {
	return errors.Join(
		RegisterImportRecovery(r, m.db),
		registry.Job(r, NewPackWorker(m.packs), registry.JobOptions{}),
		registry.Job(r, NewPackImportWorker(m.packs), registry.JobOptions{
			Timeout: func([]byte) time.Duration { return workflow.TVFileTimeout },
		}),
	)
}
