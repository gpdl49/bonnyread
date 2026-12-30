package tv

import (
	"context"
	"time"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type SearchRuntime struct {
	WithPrincipal        func(context.Context, access.Principal) context.Context
	Owner                func() string
	Clock                func() time.Time
	Authorize            func(context.Context, string, access.Target) error
	BindRequester        func(context.Context, *ent.User) (context.Context, error)
	RecordSeasonOutput   func(context.Context, SeasonSearchResult) error
	InspectRoot          func(*ent.RootFolder) (string, *int64)
	JobMetadata          func(context.Context, workflow.Args) []byte
	CaptureNZBFastTarget func(context.Context, *store.Tx, *ent.Download) error
	EnqueuePack          func(context.Context, *store.Tx, string) error
	PublishDownload      func(context.Context, *store.Tx, *ent.Download, string) error
	NotifyDownload       func(context.Context, *store.Tx, string, *ent.Download, *ent.ItemSlot, string, *ent.CatalogFile) error
}

type SearchRefusals struct {
	TorrentNotConfigured error
	ReleaseBlocked       error
}

type Search struct {
	withPrincipal        func(context.Context, access.Principal) context.Context
	db                   *store.Store
	engine               releaseparser.Engine
	managed              *managed.Service
	owner                func() string
	clock                func() time.Time
	authorize            func(context.Context, string, access.Target) error
	bindRequester        func(context.Context, *ent.User) (context.Context, error)
	recordSeasonOutput   func(context.Context, SeasonSearchResult) error
	inspectRoot          func(*ent.RootFolder) (string, *int64)
	jobMetadata          func(context.Context, workflow.Args) []byte
	captureNZBFastTarget func(context.Context, *store.Tx, *ent.Download) error
	enqueuePack          func(context.Context, *store.Tx, string) error
	publishDownload      func(context.Context, *store.Tx, *ent.Download, string) error
	notifyDownload       func(context.Context, *store.Tx, string, *ent.Download, *ent.ItemSlot, string, *ent.CatalogFile) error
	refusals             SearchRefusals
}

func NewSearch(db *store.Store, engine releaseparser.Engine, indexers *managed.Service, runtime SearchRuntime, refusals SearchRefusals) *Search {
	return &Search{
		withPrincipal: runtime.WithPrincipal, db: db, engine: engine, managed: indexers, owner: runtime.Owner, clock: runtime.Clock,
		authorize: runtime.Authorize, bindRequester: runtime.BindRequester, recordSeasonOutput: runtime.RecordSeasonOutput,
		inspectRoot: runtime.InspectRoot, jobMetadata: runtime.JobMetadata, captureNZBFastTarget: runtime.CaptureNZBFastTarget,
		enqueuePack: runtime.EnqueuePack, publishDownload: runtime.PublishDownload, notifyDownload: runtime.NotifyDownload, refusals: refusals,
	}
}

func (s *Search) enqueue(ctx context.Context, tx *store.Tx, args workflow.Args, delay time.Duration) (*rivertype.JobRow, error) {
	return workflow.Enqueue(ctx, s.db, tx, args, delay, func(args workflow.Args) []byte {
		return s.jobMetadata(ctx, args)
	})
}

type searchAttempt struct {
	workflow.Attempt
	service *Search
}

func (work searchAttempt) complete(ctx context.Context, fn func(*store.Tx) error) error {
	return work.Complete(ctx, work.service.db, fn)
}

func (s *Search) WorkEpisode(ctx context.Context, shared workflow.Attempt) error {
	return (searchAttempt{Attempt: shared, service: s}).episode(ctx)
}

func (s *Search) WorkSeason(ctx context.Context, shared workflow.Attempt) error {
	return (searchAttempt{Attempt: shared, service: s}).season(ctx)
}

func (s *Search) RegisterResolve(r *registry.Registrar) error {
	return registry.Job(r, s.ResolveWorker(), registry.JobOptions{})
}

func (s *Search) ResolveWorker() *ResolveWorker { return &ResolveWorker{search: s} }

func valueOf[T any](pointer *T) T {
	if pointer != nil {
		return *pointer
	}
	var zero T
	return zero
}
