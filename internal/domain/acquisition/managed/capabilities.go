package managed

import (
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/riverqueue/river"

	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (app *Service) IndexerCaps(ctx context.Context, row *ent.Indexer, purpose string, force bool) (acquisition.Caps, error) {
	state, err := IndexerState(ctx, app.store.Catalog, row.ID)
	if err != nil {
		return acquisition.Caps{}, err
	}
	if !force {
		now := app.clock()
		if state.CapsFetchedAt != nil && now.Sub(*state.CapsFetchedAt) < 24*time.Hour {
			return state.Caps, nil
		}
		if facet := state.Facets["api"]; IndexerFacetBlocked(facet, now) {
			return acquisition.Caps{}, &acquisition.RequestError{Class: facet.Class, RetryAt: facet.Until}
		}
	}
	client, err := app.OutboundIndexer(ctx, row, purpose)
	if err != nil {
		return acquisition.Caps{}, err
	}
	defer client.CloseIdleConnections()
	var caps acquisition.Caps
	probeErr := app.IndexerRequest(ctx, row, purpose, func() error {
		var err error
		caps, err = client.Capabilities(ctx)
		return err
	})
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := CurrentIndexer(ctx, tx.Catalog, row); err != nil {
			return err
		}
		if probeErr == nil {
			update := tx.Catalog.IndexerState.UpdateOneID(state.ID).SetCaps(caps).SetCapsFetchedAt(app.clock().UTC())
			if force {
				// An explicit connection test can recover facets disabled by credentials.
				// Budget and transport cooldown are enforced independently.
				update.SetFacets(map[string]acquisition.FacetState{})
			}
			if err := update.Exec(ctx); err != nil {
				return err
			}
		}
		return app.RecordIndexerOutcome(ctx, tx, state.ID, "api", probeErr)
	})
	if err != nil {
		return acquisition.Caps{}, err
	}
	return caps, probeErr
}

type indexerCapsWorker struct {
	river.WorkerDefaults[IndexerCapsArgs]
	app *Service
}

func (w *indexerCapsWorker) Work(ctx context.Context, job *river.Job[IndexerCapsArgs]) error {
	row, err := w.app.store.Catalog.Indexer.Get(ctx, job.Args.ID)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil || row.Version != job.Args.Version {
		return err
	}
	_, err = w.app.IndexerCaps(ctx, row, "automatic", false)
	var upstream *acquisition.RequestError
	if errors.As(err, &upstream) || errors.Is(err, ErrIndexerChanged) || ent.IsNotFound(err) {
		return nil
	}
	return err
}

func (app *Service) RegisterCaps(r *registry.Registrar) error {
	if app.driverError != nil {
		return app.driverError
	}
	return registry.Job(r, app.CapsWorker(), registry.JobOptions{})
}

func (app *Service) CapsWorker() river.Worker[IndexerCapsArgs] {
	return &indexerCapsWorker{app: app}
}
