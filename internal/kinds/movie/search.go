package movie

import (
	"context"
	"os"
	"time"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// Search owns movie search and grab jobs and their transaction operations.
type Search struct {
	rules            evaluation.CompiledRules
	store            *store.Store
	engine           releaseparser.Engine
	managed          *managed.Service
	owner            func() string
	usenetTarget     func() string
	clock            func() time.Time
	downloadSpace    func(context.Context) evaluate.Space
	withTorrentSpace func(context.Context) context.Context
	availableBytes   func(*os.Root) (*int64, error)
	jobMetadata      func(context.Context, workflow.Args) []byte
	refusals         GrabRefusals
}

// GrabRefusals keeps the same error values at the shared command boundary.
type GrabRefusals struct {
	TorrentNotConfigured error
	ReleaseBlocked       error
	DownloadExists       error
	AdoptedReadOnly      func() error
}

type SearchRuntime struct {
	Owner            func() string
	UsenetTarget     func() string
	Clock            func() time.Time
	DownloadSpace    func(context.Context) evaluate.Space
	WithTorrentSpace func(context.Context) context.Context
	AvailableBytes   func(*os.Root) (*int64, error)
	JobMetadata      func(context.Context, workflow.Args) []byte
}

func NewSearch(db *store.Store, engine releaseparser.Engine, indexers *managed.Service, runtime SearchRuntime, refusals GrabRefusals) *Search {
	return &Search{
		store: db, engine: engine, managed: indexers, owner: runtime.Owner, usenetTarget: runtime.UsenetTarget,
		clock: runtime.Clock, downloadSpace: runtime.DownloadSpace, withTorrentSpace: runtime.WithTorrentSpace,
		availableBytes: runtime.AvailableBytes, jobMetadata: runtime.JobMetadata, refusals: refusals,
	}
}

func (s *Search) enqueue(ctx context.Context, tx *store.Tx, args workflow.Args, delay time.Duration) (*rivertype.JobRow, error) {
	return workflow.Enqueue(ctx, s.store, tx, args, delay, func(args workflow.Args) []byte {
		return s.jobMetadata(ctx, args)
	})
}
