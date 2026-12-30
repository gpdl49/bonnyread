package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
)

type worker struct {
	river.WorkerDefaults[workArgs]
	app *App
}

func (*worker) Timeout(job *river.Job[workArgs]) time.Duration {
	return (*workflow.Worker)(nil).Timeout(job)
}

func (worker *worker) Work(ctx context.Context, job *river.Job[workArgs]) error {
	return worker.app.workflowWorker(worker.app.movieModule(), worker.app.tvModule()).Work(ctx, job)
}

func (work attempt) run(ctx context.Context) error {
	return work.app.workflowWorker(work.app.movieModule(), work.app.tvModule()).Run(ctx, work.shared())
}

func (work *attempt) holdTitle(ctx context.Context, titleID int64) (context.Context, error) {
	shared := work.shared()
	ctx, err := shared.HoldTitle(ctx, work.app.store, work.app.nodeID, titleID)
	work.keys = shared.Keys
	return ctx, err
}

func (work *attempt) holdLibraryKey(ctx context.Context) (context.Context, error) {
	shared := work.shared()
	ctx, err := shared.HoldLibraryKey(ctx, work.app.store, work.app.nodeID, reindexTitle)
	work.keys = shared.Keys
	return ctx, err
}

func (work attempt) releaseKeys(ctx context.Context) {
	work.shared().ReleaseKeys(ctx)
}

func workSubject(args workArgs) string { return workflow.Subject(args) }
func workQueue(args workArgs) string   { return workflow.Queue(args) }

var reindexTitle = moviecatalog.ReindexTitle

// attempt supplies the app integration fixtures with a claimed workflow job.
type attempt struct {
	app   *App
	job   *river.Job[workArgs]
	fence store.Fence
	keys  *jobkey.Ring
}

func (work attempt) shared() workflow.Attempt {
	return workflow.Attempt{Job: work.job, Fence: work.fence, Keys: work.keys}
}

func (work attempt) complete(ctx context.Context, fn func(*store.Tx) error) error {
	return work.shared().Complete(ctx, work.app.store, fn)
}

func (work attempt) movieAttempt() *movie.DownloadAttempt {
	return work.app.movieAttempt(work.shared())
}
func (work attempt) tvAttempt() *tv.DownloadAttempt { return work.app.tvAttempt(work.shared()) }

func (work attempt) inspectImportPayload(ctx context.Context, id, storage string) (placement.Effect, error) {
	return work.movieAttempt().InspectImportPayload(ctx, id, storage)
}

func (work attempt) applyDownloadPolicy(ctx context.Context, row *ent.Download, subject downloads.PolicySubject, obs *dlclient.Observation) (*ent.Download, *downloads.PolicyFailure, error) {
	return work.app.downloadPolicy(work.shared()).Apply(ctx, row, subject, obs)
}

func (work attempt) contentCheck(ctx context.Context, row *ent.Download, mediaKind string, files []dlclient.File, caps dlclient.Caps) (string, error) {
	return checkDownloadContent(work.app, work.shared(), ctx, row, mediaKind, files, caps)
}

func (work attempt) checkKeys(ctx context.Context, tx *store.Tx) error {
	return work.shared().CheckKeys(ctx, tx)
}

func (work attempt) holdRoot(ctx context.Context, rootID string) (func(), error) {
	return work.shared().HoldRoot(ctx, rootID, rootSlotWait)
}

// workArgs retains the existing stored-job replay fixture unchanged.
type workArgs = workflow.Args
