package app

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/movie"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
)

// fallbackTTL expires Fallback holds (EVL-079). GrabDecision rows are
// kept for decisionRetention and pruned by the evaluation.history
// housekeeper (EVL-099).
const fallbackTTL = movie.FallbackTTL

// Bonnyread reason codes recorded on automatic grab decisions, additive
// under EVL-111.
const (
	// DownloadExists: a Download for the same release already exists for
	// the movie (a terminal Download that was not blocklisted).
	DownloadExists = movie.DownloadExists
	// UntrustedNZBOrigin mirrors the search verdict reason: the release has
	// no NZB link on the indexer's origin.
	UntrustedNZBOrigin = movie.UntrustedNZBOrigin
)

// grabCandidate is one release offered to automatic grabbing.
type grabCandidate struct {
	key       string // stored result ID, "managed:<indexer>:<key>"
	indexerID string
	release   acquisition.Release // carries the NZB link with the API key removed
	source    pendinggrab.Source
	firstSeen time.Time
	hold      *ent.PendingGrab // the existing hold for this release, if any
}

func newGrabCandidate(key, indexerID string, release acquisition.Release, source pendinggrab.Source, firstSeen time.Time) grabCandidate {
	return grabCandidate{key: key, indexerID: indexerID, release: release, source: source, firstSeen: firstSeen.UTC()}
}

func delayParams(d evaluate.Decision) map[string]any {
	for _, f := range d.Findings {
		if f.Code == evaluate.Delay && f.Outcome == evaluate.Defer {
			return map[string]any{"code": string(evaluate.Delay), "until": f.Params["until"],
				"protocol": f.Params["protocol"], "delaySeconds": f.Params["delaySeconds"]}
		}
	}
	return nil
}

func deleteHold(ctx context.Context, tx *store.Tx, hold *ent.PendingGrab) error {
	if hold == nil {
		return nil
	}
	err := tx.Catalog.PendingGrab.DeleteOneID(hold.ID).Exec(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	return err
}

func (app *App) addAutograbWorkers(workers *river.Workers) {
	river.AddWorker(workers, app.movieSearch().ResolveWorker())
	river.AddWorker(workers, &tvPendingResolveWorker{app: app})
}
