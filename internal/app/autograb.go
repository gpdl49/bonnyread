package app

import (
	"github.com/riverqueue/river"
)

func (app *App) addAutograbWorkers(workers *river.Workers) {
	river.AddWorker(workers, app.movieSearch().ResolveWorker())
	river.AddWorker(workers, app.tvSearch().ResolveWorker())
}
