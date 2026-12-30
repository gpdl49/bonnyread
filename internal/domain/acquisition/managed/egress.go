package managed

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/egress"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store"

	"context"
	"fmt"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
)

func (app *Service) OutboundIndexer(ctx context.Context, row *ent.Indexer, purpose string) (acquisition.IndexerDriver, error) {
	metrics.Secrets.Add(row.APIKey)
	proxy, solver, _, err := app.resolveOutbound(ctx, settings.Trackers(), row.ProxyID, row.SolverID)
	if err != nil {
		return nil, err
	}
	beforeReplay := func(ctx context.Context) error { return app.AwaitIndexerSlot(ctx, row, purpose) }
	if factory := app.drivers[row.Driver]; factory != nil {
		return factory(ctx, row, proxy, solver, beforeReplay)
	}
	return acquisition.NewIndexerWithEgress(row.BaseURL, row.APIKey, proxy, solver, beforeReplay)
}

// The factory table is assembled once; indexer settings stay in the stored row.
type driverFactory func(context.Context, *ent.Indexer, *httpx.Proxy, *httpx.Solver, func(context.Context) error) (acquisition.IndexerDriver, error)

func (app *Service) registerDrivers() (map[indexer.Driver]driverFactory, error) {
	newznab := func(_ context.Context, row *ent.Indexer, proxy *httpx.Proxy, solver *httpx.Solver, replay func(context.Context) error) (acquisition.IndexerDriver, error) {
		return acquisition.NewIndexerWithEgress(row.BaseURL, row.APIKey, proxy, solver, replay)
	}
	definitions := []struct {
		driver  indexer.Driver
		factory driverFactory
	}{
		{indexer.DriverNewznab, newznab},
		{indexer.DriverTorznab, newznab},
		{indexer.DriverCardigann, func(ctx context.Context, row *ent.Indexer, proxy *httpx.Proxy, solver *httpx.Solver, replay func(context.Context) error) (acquisition.IndexerDriver, error) {
			return app.cardigannIndexer(ctx, row, proxy, solver, replay)
		}},
		{indexer.DriverNative, func(_ context.Context, row *ent.Indexer, proxy *httpx.Proxy, solver *httpx.Solver, replay func(context.Context) error) (acquisition.IndexerDriver, error) {
			return app.nativeIndexer(row, proxy, solver, replay)
		}},
		{indexer.DriverRss, func(_ context.Context, row *ent.Indexer, proxy *httpx.Proxy, solver *httpx.Solver, replay func(context.Context) error) (acquisition.IndexerDriver, error) {
			return newRSSIndexer(row, proxy, solver, replay)
		}},
	}
	factories := make(map[indexer.Driver]driverFactory, len(definitions))
	for _, entry := range definitions {
		if factories[entry.driver] != nil {
			return nil, fmt.Errorf("duplicate managed indexer driver %q", entry.driver)
		}
		factories[entry.driver] = entry.factory
	}
	return factories, nil
}

func (app *Service) AssignOutbound(ctx context.Context, id, tag string, patch func(*ent.Indexer)) (out *ent.Indexer, err error) {
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := ReadIndexer(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if tag != versionTag(row.Version) {
			return problem(412, "precondition_failed", "The outbound settings changed. Reload and try again.")
		}
		patch(row)
		out, err = egress.AssignOutbound(ctx, tx, row, func(ctx context.Context, tx *store.Tx, saved *ent.Indexer) error {
			_, err := app.store.Queue.InsertTx(ctx, tx.SQL, IndexerCapsArgs{ID: id, Version: saved.Version}, nil)
			return err
		})
		if err != nil {
			return err
		}
		return publishIndexerChange(ctx, tx, audit, id, "outbound_assigned")
	})
	return out, err
}
