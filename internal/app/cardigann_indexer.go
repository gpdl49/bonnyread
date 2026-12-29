package app

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/engine"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexerstate"
)

// indexerDriver is what search, RSS and grab need from an indexer
// (03-acquisition §2). Newznab/Torznab and Cardigann implement it.
type indexerDriver interface {
	Capabilities(context.Context) (acquisition.Caps, error)
	Query(context.Context, url.Values, int, int) (acquisition.Page, error)
	FetchTorrent(context.Context, string) ([]byte, error)
	FetchNZB(context.Context, string) ([]byte, error)
	CloseIdleConnections()
}

var _ indexerDriver = (*acquisition.IndexerClient)(nil)

// cardigannIndexer adapts the Cardigann engine client to indexerDriver.
type cardigannIndexer struct {
	client  *engine.Client
	http    *httpx.Client
	solver  *httpx.Solver
	session *cardigannSession
	redact  func(string) string
}

func (app *App) cardigannIndexer(ctx context.Context, row *ent.Indexer, proxy *httpx.Proxy, solver *httpx.Solver, beforeReplay func(context.Context) error) (*cardigannIndexer, error) {
	resolved, err := definitions.ResolveFor(ctx, app.store.Catalog, row.DefinitionID, row.DefinitionPin)
	if errors.Is(err, definitions.ErrDefinitionNotFound) {
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	if err != nil {
		return nil, err
	}
	if err := recordDefinitionUsed(ctx, app.store.Catalog, row.ID, resolved.SHA256); err != nil {
		return nil, err
	}
	def, err := engine.Parse(row.DefinitionID+".yml", resolved.Body)
	if err != nil {
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	base, err := url.Parse(row.BaseURL)
	if err != nil {
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	client, err := httpx.New(httpx.Policy{
		Purpose: "indexer", Host: base.Hostname(), Class: httpx.AdminConfigured, Timeout: 30 * time.Second,
		MaxResponseBytes: 8 << 20, DisableRetries: true, Proxy: proxy, EnvironmentProxy: proxy == nil && solver == nil,
		UserAgent: "Mozilla/5.0 (compatible; bonnyread)",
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
	engineClient, err := engine.NewClient(def, base, row.Settings, doer)
	if err != nil {
		client.CloseIdleConnections()
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	session := &cardigannSession{app: app, indexerID: row.ID, fingerprint: cardigannFingerprint(row, resolved.SHA256)}
	if err := session.load(ctx, engineClient); err != nil {
		client.CloseIdleConnections()
		return nil, err
	}
	engineClient.LoginGate = session.gate(engineClient)
	var secrets []string
	for _, s := range def.Settings {
		if s.Secret() && row.Settings[s.Name] != "" {
			secrets = append(secrets, row.Settings[s.Name])
		}
	}
	return &cardigannIndexer{client: engineClient, http: client, solver: solver, session: session,
		redact: httpx.Redactor(secrets...)}, nil
}

type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

// save persists cookies the site rotated during a request.
func (c *cardigannIndexer) save(ctx context.Context) {
	c.session.saveCookies(context.WithoutCancel(ctx), c.client)
}

func (c *cardigannIndexer) Capabilities(context.Context) (acquisition.Caps, error) {
	return c.client.Def.Caps(), nil
}

// Query runs one Cardigann search. Cardigann has no paging, so only the
// first page has results.
func (c *cardigannIndexer) Query(ctx context.Context, values url.Values, offset, limit int) (acquisition.Page, error) {
	if offset > 0 {
		return acquisition.Page{}, nil
	}
	releases, err := c.client.Search(ctx, values)
	c.save(ctx)
	if err != nil {
		return acquisition.Page{}, cardigannError(err)
	}
	page := acquisition.Page{Count: len(releases)}
	for _, r := range releases[:min(len(releases), limit)] {
		r.Title = c.redact(r.Title)
		r.GUID = c.redact(r.GUID)
		// A magnet's tracker URLs can carry a passkey, and only Download is
		// kept from view (ACQ-062).
		delete(r.Attributes, "magneturl")
		for name, value := range r.Attributes {
			r.Attributes[name] = c.redact(value)
		}
		page.Releases = append(page.Releases, r)
	}
	return page, nil
}

func (c *cardigannIndexer) FetchTorrent(ctx context.Context, raw string) ([]byte, error) {
	payload, err := c.client.Download(ctx, raw)
	c.save(ctx)
	if err != nil {
		return nil, cardigannError(err)
	}
	if payload.Magnet != "" {
		return []byte(payload.Magnet), nil
	}
	return payload.Torrent, nil
}

func (c *cardigannIndexer) FetchNZB(context.Context, string) ([]byte, error) {
	return nil, &acquisition.RequestError{Class: "definition"}
}

func (c *cardigannIndexer) CloseIdleConnections() {
	c.http.CloseIdleConnections()
	if c.solver != nil {
		c.solver.CloseIdleConnections()
	}
}

// cardigannError maps engine errors to acquisition classes; template and
// extraction failures on a live response are definition errors (ACQ-032).
func cardigannError(err error) error {
	if err == nil {
		return nil
	}
	var requestErr *acquisition.RequestError
	if errors.As(err, &requestErr) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var definitionErr *engine.DefinitionError
	if errors.As(err, &definitionErr) || strings.Contains(err.Error(), "cardigann") {
		return &acquisition.RequestError{Class: "definition"}
	}
	return &acquisition.RequestError{Class: "transient"}
}

// recordDefinitionUsed notes the body in use; a different one than before
// raises the "definition changed" notice (ACQ-053).
func recordDefinitionUsed(ctx context.Context, catalog *ent.Client, indexerID, sha string) error {
	state, err := indexerState(ctx, catalog, indexerID)
	if err != nil || state.DefinitionUsed == sha {
		return err
	}
	update := catalog.IndexerState.Update().
		Where(indexerstate.IDEQ(state.ID), indexerstate.DefinitionUsedEQ(state.DefinitionUsed)).SetDefinitionUsed(sha)
	if state.DefinitionUsed != "" {
		update.SetDefinitionChangedAt(time.Now().UTC())
	}
	return update.Exec(ctx)
}
