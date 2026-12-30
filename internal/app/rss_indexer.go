package app

import (
	"context"
	"net/http"
	"net/url"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/rssfeed"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// rssIndexer adapts the generic RSS driver (03-acquisition §2.5, ACQ-021) to
// acquisition.IndexerDriver. Requests go through the indexer's tracker HTTP client, so
// the egress proxy, solver and rate slot apply (ACQ-114).
type rssIndexer struct {
	client *rssfeed.Client
	http   *httpx.Client
	solver *httpx.Solver
}

var _ acquisition.IndexerDriver = (*rssIndexer)(nil)

func newRSSIndexer(row *ent.Indexer, proxy *httpx.Proxy, solver *httpx.Solver, beforeReplay func(context.Context) error) (*rssIndexer, error) {
	base, err := url.Parse(row.BaseURL)
	if err != nil || base.Hostname() == "" {
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	client, err := httpx.New(httpx.Policy{
		Purpose: "indexer", Host: base.Hostname(), Class: httpx.AdminConfigured, Timeout: 30 * time.Second,
		MaxResponseBytes: rssfeed.MaxResponseBytes, DisableRetries: true, Proxy: proxy, EnvironmentProxy: proxy == nil && solver == nil,
		UserAgent: "bonnyread (+https://github.com/gpdl49/bonnyread)",
	})
	if err != nil {
		return nil, err
	}
	doer := doerFunc(func(req *http.Request) (*http.Response, error) {
		if solver == nil {
			return client.Do(req)
		}
		resp, _, err := solver.Do(client, req, acquisition.IsChallenge, beforeReplay)
		return resp, err
	})
	metrics.Secrets.Add(rssfeed.Secrets(row.Settings)...)
	feed, err := rssfeed.New(rssfeed.Config{Base: base, Settings: row.Settings, HTTP: doer})
	if err != nil {
		client.CloseIdleConnections()
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	return &rssIndexer{client: feed, http: client, solver: solver}, nil
}

func (r *rssIndexer) Capabilities(context.Context) (acquisition.Caps, error) {
	return r.client.Capabilities(), nil
}

func (r *rssIndexer) Query(ctx context.Context, values url.Values, offset, limit int) (acquisition.Page, error) {
	return r.client.Query(ctx, values, offset, limit)
}

func (r *rssIndexer) FetchTorrent(ctx context.Context, download string) ([]byte, error) {
	return r.client.Fetch(ctx, download, true)
}

func (r *rssIndexer) FetchNZB(ctx context.Context, download string) ([]byte, error) {
	return r.client.Fetch(ctx, download, false)
}

func (r *rssIndexer) CloseIdleConnections() {
	r.http.CloseIdleConnections()
	if r.solver != nil {
		r.solver.CloseIdleConnections()
	}
}

// testRSSIndexer reads the feed once, as its caps come from code.
func (app *App) testRSSIndexer(ctx context.Context, row *ent.Indexer) error {
	driver, err := app.outboundIndexer(ctx, row, "interactive")
	if err != nil {
		return rssTestProblem(err)
	}
	defer driver.CloseIdleConnections()
	feed := driver.(*rssIndexer)
	testErr := app.indexerRequest(ctx, row, "interactive", func() error { return feed.client.Test(ctx) })
	if err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if row.Edges.State == nil {
			return nil
		}
		return app.recordIndexerOutcome(ctx, tx, row.Edges.State.ID, "api", testErr)
	}); err != nil {
		return err
	}
	return rssTestProblem(testErr)
}

func rssTestProblem(err error) error {
	result := nativeTestProblem(err)
	if p, ok := result.(*httpapi.Problem); ok && p.Code == "definition_error" {
		return problem(422, "definition_error", "The feed is not RSS or Atom, or its settings are invalid.")
	}
	return result
}

func validateRSSIndexer(row *ent.Indexer) error {
	if row.DefinitionID != "" {
		return problem(400, "validation_failed", "RSS indexers take no definition.")
	}
	if err := rssfeed.Validate(row.BaseURL, row.Settings); err != nil {
		return problem(400, "validation_failed", "Check the RSS settings: "+err.Error()+".")
	}
	return nil
}

// indexerProtocol is the protocol of a stored indexer's releases.
func indexerProtocol(row *ent.Indexer) model.ReleaseProtocol {
	return acquisition.DriverProtocol(string(row.Driver), row.Settings)
}
