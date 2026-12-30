package app

import (
	"context"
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
	return worker.app.workflowWorker().Work(ctx, job)
}

func (work attempt) run(ctx context.Context) error {
	return work.app.workflowWorker().Run(ctx, work.shared())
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
