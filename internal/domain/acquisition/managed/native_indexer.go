package app

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native/drivers"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersession"
	"github.com/gpdl49/bonnyread/internal/platform/store/schema"
)

// nativeIndexer adapts a native tracker driver (03-acquisition §2.3) to
// acquisition.IndexerDriver. Requests go through the indexer's tracker HTTP client, so the
// shared egress proxy, solver and rate slot apply (ACQ-114).
type nativeIndexer struct {
	driver  *native.Driver
	tracker native.Tracker
	http    *httpx.Client
	solver  *httpx.Solver
	redact  func(string) string
}

var _ acquisition.IndexerDriver = (*nativeIndexer)(nil)

func (app *App) nativeIndexer(row *ent.Indexer, proxy *httpx.Proxy, solver *httpx.Solver, beforeReplay func(context.Context) error) (*nativeIndexer, error) {
	driver, ok := drivers.Lookup(row.DefinitionID)
	if !ok {
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	base, err := url.Parse(row.BaseURL)
	if err != nil || base.Hostname() == "" {
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	client, err := httpx.New(httpx.Policy{
		Purpose: "indexer", Host: base.Hostname(), Class: httpx.AdminConfigured, Timeout: 30 * time.Second,
		MaxResponseBytes: native.MaxResponseBytes, DisableRetries: true, Proxy: proxy, EnvironmentProxy: proxy == nil && solver == nil,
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
	session := &nativeSession{app: app, indexerID: row.ID, fingerprint: cardigannFingerprint(row, "native:"+driver.ID)}
	tracker, err := driver.New(native.Config{Base: base, Settings: row.Settings, HTTP: doer, Session: session})
	if err != nil {
		client.CloseIdleConnections()
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	secrets := driver.Secrets(row.Settings)
	metrics.Secrets.Add(secrets...)
	return &nativeIndexer{driver: driver, tracker: tracker, http: client, solver: solver,
		redact: httpx.Redactor(secrets...)}, nil
}

func (n *nativeIndexer) Capabilities(context.Context) (acquisition.Caps, error) {
	return n.driver.CapsCopy(), nil
}

func (n *nativeIndexer) Query(ctx context.Context, values url.Values, offset, limit int) (acquisition.Page, error) {
	page, err := n.tracker.Query(ctx, values, offset, limit)
	if err != nil {
		return acquisition.Page{}, err
	}
	for i := range page.Releases {
		r := &page.Releases[i]
		r.Title, r.GUID = n.redact(r.Title), n.redact(r.GUID)
		// Only Download may carry credentials, and it is kept from view
		// (ACQ-062).
		delete(r.Attributes, "magneturl")
		for name, value := range r.Attributes {
			r.Attributes[name] = n.redact(value)
		}
	}
	return page, nil
}

func (n *nativeIndexer) FetchTorrent(ctx context.Context, download string) ([]byte, error) {
	return n.tracker.Fetch(ctx, download)
}

func (n *nativeIndexer) FetchNZB(context.Context, string) ([]byte, error) {
	return nil, &acquisition.RequestError{Class: "definition"}
}

func (n *nativeIndexer) CloseIdleConnections() {
	n.http.CloseIdleConnections()
	if n.solver != nil {
		n.solver.CloseIdleConnections()
	}
}

// testNativeIndexer checks the credentials with the driver's own test call,
// as caps come from code (ACQ-072).
func (app *App) testNativeIndexer(ctx context.Context, row *ent.Indexer) error {
	driver, err := app.outboundIndexer(ctx, row, "interactive")
	if err != nil {
		return nativeTestProblem(err)
	}
	defer driver.CloseIdleConnections()
	n := driver.(*nativeIndexer)
	testErr := app.indexerRequest(ctx, row, "interactive", func() error { return n.tracker.Test(ctx) })
	if err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if row.Edges.State == nil {
			return nil
		}
		return app.recordIndexerOutcome(ctx, tx, row.Edges.State.ID, "api", testErr)
	}); err != nil {
		return err
	}
	return nativeTestProblem(testErr)
}

func nativeTestProblem(err error) error {
	var upstream *acquisition.RequestError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &upstream) && upstream.Class == "auth":
		return problem(422, "upstream_auth_failed", "The indexer rejected its credentials.")
	case errors.As(err, &upstream) && upstream.Class == "definition":
		return problem(422, "definition_error", "The native driver cannot use these settings.")
	case errors.As(err, &upstream) && (upstream.Class == "rate_limited" || upstream.Class == "budget_denied" || upstream.Class == "spacing"):
		return &httpapi.IndexerTestLimited{RetryAt: upstream.RetryAt}
	default:
		return problem(503, "provider_unavailable", "Could not reach the indexer.")
	}
}

// nativeMinInterval keeps a native indexer at least as far apart as its
// driver requires (ACQ-064).
func nativeMinInterval(row *ent.Indexer, configured time.Duration) time.Duration {
	if row.Driver != indexer.DriverNative {
		return configured
	}
	if driver, ok := drivers.Lookup(row.DefinitionID); ok {
		return max(configured, driver.Delay())
	}
	return max(configured, native.DefaultRequestDelay)
}

func validateNativeIndexer(row *ent.Indexer) error {
	driver, ok := drivers.Lookup(row.DefinitionID)
	if !ok {
		return problem(400, "validation_failed", "Choose a native driver.")
	}
	if err := driver.Validate(row.Settings); err != nil {
		return problem(400, "validation_failed", "Check the native driver settings: "+err.Error()+".")
	}
	return nil
}

func (app *App) ListNativeIndexerDrivers(context.Context) ([]gen.NativeIndexerDriver, error) {
	result := []gen.NativeIndexerDriver{}
	for _, d := range drivers.All() {
		item := gen.NativeIndexerDriver{Id: d.ID, Name: d.Name, BaseUrl: d.BaseURL, Protocol: "torrent",
			Supersedes: append([]string{}, d.Supersedes...), Assumptions: append([]string{}, d.Assumptions...),
			RequestDelaySeconds: float32(d.Delay().Seconds()), Settings: []gen.NativeIndexerSetting{}}
		for _, s := range d.Settings {
			setting := gen.NativeIndexerSetting{Name: s.Name, Label: s.Label, Secret: s.Secret, Required: s.Required}
			if s.Help != "" {
				help := s.Help
				setting.Help = &help
			}
			item.Settings = append(item.Settings, setting)
		}
		result = append(result, item)
	}
	return result, nil
}

// nativeSession stores a native driver's login token in the indexer's shared
// IndexerSession row, so every node reuses it (ACQ-011, ACQ-118). The token
// is kept as a sensitive session cookie named "token".
type nativeSession struct {
	app         *App
	indexerID   string
	fingerprint string
}

func (s *nativeSession) Load(ctx context.Context) (native.Session, bool, error) {
	row, err := s.app.store.Catalog.IndexerSession.Query().Where(indexersession.IndexerIDEQ(s.indexerID)).Only(ctx)
	if ent.IsNotFound(err) {
		return native.Session{}, false, nil
	}
	if err != nil || row.Fingerprint != s.fingerprint {
		return native.Session{}, false, err
	}
	for _, cookie := range row.Cookies {
		if cookie.Name == "token" && cookie.Value != "" {
			session := native.Session{Token: cookie.Value}
			if cookie.Expires > 0 {
				session.Expires = time.UnixMilli(cookie.Expires)
			}
			return session, true, nil
		}
	}
	return native.Session{}, false, nil
}

func (s *nativeSession) Save(ctx context.Context, session native.Session) error {
	cookie := schema.SessionCookie{Name: "token", Value: session.Token}
	if !session.Expires.IsZero() {
		cookie.Expires = session.Expires.UnixMilli()
	}
	cookies := []schema.SessionCookie{cookie}
	now := time.Now().UnixMilli()
	for range 2 {
		n, err := s.app.store.Catalog.IndexerSession.Update().Where(indexersession.IndexerIDEQ(s.indexerID)).
			SetFingerprint(s.fingerprint).SetCookies(cookies).SetObtainedAtMs(now).SetObtainedBy("login").Save(ctx)
		if err != nil || n == 1 {
			return err
		}
		err = s.app.store.Catalog.IndexerSession.Create().SetIndexerID(s.indexerID).SetFingerprint(s.fingerprint).
			SetCookies(cookies).SetObtainedAtMs(now).SetObtainedBy("login").Exec(ctx)
		if !ent.IsConstraintError(err) {
			return err
		}
		// Another node created the row meanwhile; update it.
	}
	return nil
}
