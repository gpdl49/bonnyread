package tv

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type Module struct {
	db      *store.Store
	packs   func() *Packs
	search  func() *Search
	attempt func(workflow.Attempt) *DownloadAttempt
	seed    workflow.Action
}

func NewModule(db *store.Store, packs func() *Packs, search func() *Search,
	attempt func(workflow.Attempt) *DownloadAttempt, seed workflow.Action,
) *Module {
	return &Module{db: db, packs: packs, search: search, attempt: attempt, seed: seed}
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

func (m *Module) RegisterResolve(r *registry.Registrar) error {
	return m.search().RegisterResolve(r)
}

func (m *Module) HealthChecks(inspect RootInspection, downloader func() UsenetObserver, downloadDir func() string) []health.Check {
	return []health.Check{
		NewRootHealthCheck(m.db, inspect),
		NewClientHealthCheck(m.db, downloader, downloadDir),
	}
}

func (*Module) RecoverySchedule() schedule.Def { return ImportRecoverySchedule() }

func (m *Module) Actions() workflow.KindActions {
	bind := func(run func(*DownloadAttempt, context.Context) error) workflow.Action {
		return func(ctx context.Context, work workflow.Attempt) error {
			return run(m.attempt(work), ctx)
		}
	}
	return workflow.KindActions{
		Search: func(ctx context.Context, work workflow.Attempt) error {
			return m.search().WorkEpisode(ctx, work)
		},
		SearchSeason: func(ctx context.Context, work workflow.Attempt) error {
			return m.search().WorkSeason(ctx, work)
		},
		Download: bind((*DownloadAttempt).Download), Import: bind((*DownloadAttempt).Import),
		ReleaseSource: bind((*DownloadAttempt).ReleaseSource),
		Seed:          m.seed, CleanupClient: bind((*DownloadAttempt).CleanupClient),
		CleanRetired: bind((*DownloadAttempt).CleanRetired), WriteMetadata: bind((*DownloadAttempt).WriteMetadata),
		Extract: bind(func(work *DownloadAttempt, ctx context.Context) error {
			return work.Staging().ExtractPayload(ctx)
		}),
		Process: bind(func(work *DownloadAttempt, ctx context.Context) error {
			return work.Staging().ProcessingStep(ctx)
		}),
	}
}
