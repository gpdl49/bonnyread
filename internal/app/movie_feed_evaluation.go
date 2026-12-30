package app

import (
	"github.com/riverqueue/river"
)

func (app *App) addIndexerWorkers(workers *river.Workers) {
	river.AddWorker(workers, app.managed.DispatchWorker())
	river.AddWorker(workers, app.managed.RSSWorker())
	river.AddWorker(workers, app.managed.CapsWorker())
	river.AddWorker(workers, app.managed.EvaluateWorker(app.movieSearch().PrepareFeed))
	river.AddWorker(workers, app.managed.AutomaticWorker())
	app.addAutograbWorkers(workers)
}
