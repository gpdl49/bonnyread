package movie

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/importing/metadatawriter"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
)

type Module struct {
	search        *Search
	attempt       func(workflow.Attempt) *DownloadAttempt
	seed          workflow.Action
	writeMetadata func(context.Context, int64, []metadatawriter.MetadataWriter) error
}

func NewModule(search *Search, attempt func(workflow.Attempt) *DownloadAttempt, seed workflow.Action,
	writeMetadata func(context.Context, int64, []metadatawriter.MetadataWriter) error,
) *Module {
	return &Module{search: search, attempt: attempt, seed: seed, writeMetadata: writeMetadata}
}

func (*Module) Name() string { return "movie" }

func (m *Module) Register(r *registry.Registrar) error {
	return m.search.RegisterResolve(r)
}

func (m *Module) Actions() workflow.KindActions {
	bind := func(run func(*DownloadAttempt, context.Context) error) workflow.Action {
		return func(ctx context.Context, work workflow.Attempt) error {
			return run(m.attempt(work), ctx)
		}
	}
	return workflow.KindActions{
		Search: m.search.Work, Download: bind((*DownloadAttempt).Download),
		Import: bind((*DownloadAttempt).ImportFile), Reindex: bind((*DownloadAttempt).Reindex),
		ReleaseSource: bind((*DownloadAttempt).ReleaseMovieSource),
		Seed:          m.seed, CleanupClient: bind((*DownloadAttempt).CleanupClient),
		CleanRetired: bind((*DownloadAttempt).CleanRetired),
		WriteMetadata: bind(func(work *DownloadAttempt, ctx context.Context) error {
			return work.WriteMetadata(ctx, m.writeMetadata)
		}),
		Extract: bind(func(work *DownloadAttempt, ctx context.Context) error {
			return work.Staging().ExtractPayload(ctx)
		}),
		Process: bind(func(work *DownloadAttempt, ctx context.Context) error {
			return work.Staging().ProcessingStep(ctx)
		}),
	}
}
