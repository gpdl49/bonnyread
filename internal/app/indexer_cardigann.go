package app

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann/v11"
	"github.com/gpdl49/bonnyread/internal/httpx"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/indexersession"
)

// indexerDriver is what search, RSS and grab need from an indexer driver.
// Newznab/Torznab use acquisition.IndexerClient; Cardigann uses
// cardigannDriver over the v11 runtime.
type indexerDriver interface {
	Capabilities(context.Context) (acquisition.Caps, error)
	Query(context.Context, url.Values, int, int) (acquisition.Page, error)
	FetchTorrent(context.Context, string) ([]byte, error)
	FetchNZB(context.Context, string) ([]byte, error)
	CloseIdleConnections()
}

var (
	_ indexerDriver = (*acquisition.IndexerClient)(nil)
	_ indexerDriver = (*cardigannDriver)(nil)
)

// cardigannDriver runs one indexer's definition body from the active set.
// Login cookies are persisted in indexer_sessions after each call so other
// calls and nodes reuse the session instead of logging in again.
type cardigannDriver struct {
	app     *App
	row     *ent.Indexer
	site    *v11.Site
	http    *httpx.Client
	cookies []*http.Cookie
}

func (app *App) outboundCardigann(ctx context.Context, row *ent.Indexer, proxy *httpx.Proxy, purpose string) (*cardigannDriver, error) {
	if row.DefinitionID == nil {
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	definition, err := app.store.ActiveDefinition(ctx, feed.DefaultName, *row.DefinitionID)
	if errors.Is(err, store.ErrDefinitionNotFound) {
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(row.BaseURL)
	if err != nil {
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	client, err := httpx.New(httpx.Policy{
		Purpose: "indexer", Host: base.Hostname(), Class: httpx.AdminConfigured,
		Timeout: 30 * time.Second, MaxResponseBytes: 8 << 20, DisableRetries: true,
		Proxy: proxy, EnvironmentProxy: proxy == nil,
		UserAgent: "bonnyread (+https://github.com/gpdl49/bonnyread)",
		BeforeRequest: func(ctx context.Context) error {
			return app.awaitIndexerSlot(ctx, row, purpose)
		},
	})
	if err != nil {
		return nil, err
	}
	cookies, err := app.indexerSessionCookies(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	site, err := v11.NewSite(definition.ID, definition.Body, v11.SiteOptions{
		BaseURL: row.BaseURL, Settings: row.DefinitionSettings, HTTP: client, Cookies: cookies,
	})
	if err != nil {
		client.CloseIdleConnections()
		return nil, err
	}
	return &cardigannDriver{app: app, row: row, site: site, http: client, cookies: cookies}, nil
}

func (app *App) indexerSessionCookies(ctx context.Context, id string) ([]*http.Cookie, error) {
	session, err := app.store.Catalog.IndexerSession.Query().Where(indexersession.IndexerIDEQ(id)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cookies []*http.Cookie
	for _, c := range session.Cookies {
		if !c.Expires.IsZero() && c.Expires.Before(time.Now()) {
			continue
		}
		cookies = append(cookies, &http.Cookie{Name: c.Name, Value: c.Value, Domain: c.Domain, Path: c.Path,
			Expires: c.Expires, Secure: c.Secure, HttpOnly: c.HTTPOnly})
	}
	return cookies, nil
}

// persist stores the site's session cookies when they changed.
func (d *cardigannDriver) persist(ctx context.Context) error {
	current := d.site.Cookies()
	if slices.EqualFunc(current, d.cookies, func(a, b *http.Cookie) bool { return a.String() == b.String() }) {
		return nil
	}
	stored := make([]acquisition.SessionCookie, 0, len(current))
	for _, c := range current {
		stored = append(stored, acquisition.SessionCookie{Name: c.Name, Value: c.Value, Domain: c.Domain, Path: c.Path,
			Expires: c.Expires, Secure: c.Secure, HTTPOnly: c.HttpOnly})
	}
	err := d.app.store.Transact(ctx, func(tx *store.Tx) error {
		if _, err := tx.Catalog.IndexerSession.Delete().Where(indexersession.IndexerIDEQ(d.row.ID)).Exec(ctx); err != nil {
			return err
		}
		if len(stored) == 0 {
			return nil
		}
		return tx.Catalog.IndexerSession.Create().SetIndexerID(d.row.ID).SetCookies(stored).SetObtainedAt(time.Now().UTC()).Exec(ctx)
	})
	if err == nil {
		d.cookies = current
	}
	return err
}

// Capabilities reports the definition's caps with Newznab mode names as the
// planner uses them ("movie", "tv"), not Cardigann's "movie-search".
func (d *cardigannDriver) Capabilities(context.Context) (acquisition.Caps, error) {
	caps := d.site.Caps()
	modes := make(map[string][]string, len(caps.Modes))
	for mode, params := range caps.Modes {
		modes[strings.TrimSuffix(mode, "-search")] = params
	}
	caps.Modes = modes
	return caps, nil
}

// Query maps the Newznab-shaped query planned by acquisition onto a
// Cardigann search. Cardigann searches return one page, so offsets past the
// first return an empty page and end the caller's paging.
func (d *cardigannDriver) Query(ctx context.Context, values url.Values, offset, limit int) (acquisition.Page, error) {
	if offset > 0 {
		return acquisition.Page{}, nil
	}
	q := v11.Query{Keywords: values.Get("q"), Limit: limit}
	switch values.Get("t") {
	case "movie":
		q.Mode = "movie-search"
	case "tvsearch":
		q.Mode = "tv-search"
	default:
		q.Mode = "search"
	}
	if id := values.Get("imdbid"); id != "" {
		q.IMDBID = "tt" + strings.TrimPrefix(id, "tt")
	}
	number := func(key string) int {
		n, _ := strconv.Atoi(values.Get(key))
		return n
	}
	q.TMDBID, q.TVDBID, q.Year, q.Season, q.Episode = number("tmdbid"), number("tvdbid"), number("year"), number("season"), number("ep")
	for raw := range strings.SplitSeq(values.Get("cat"), ",") {
		if id, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && id > 0 {
			q.Categories = append(q.Categories, id)
		}
	}
	releases, err := d.site.Search(ctx, q)
	if perr := d.persist(ctx); err == nil {
		err = perr
	}
	if err != nil {
		return acquisition.Page{}, err
	}
	return acquisition.Page{Releases: releases, Count: len(releases)}, nil
}

// FetchTorrent runs the definition's download step for a release link and
// returns the .torrent payload. A download step that yields only a magnet
// is not supported at grab time yet; releases whose extracted download is a
// magnet never reach this path.
func (d *cardigannDriver) FetchTorrent(ctx context.Context, link string) ([]byte, error) {
	data, magnet, err := d.site.Download(ctx, link)
	if perr := d.persist(ctx); err == nil {
		err = perr
	}
	if err != nil {
		return nil, err
	}
	if magnet != "" || len(data) < 2 || data[0] != 'd' || data[len(data)-1] != 'e' {
		return nil, &acquisition.RequestError{Class: "definition"}
	}
	return data, nil
}

func (d *cardigannDriver) FetchNZB(context.Context, string) ([]byte, error) {
	return nil, &acquisition.RequestError{Class: "definition"}
}

func (d *cardigannDriver) CloseIdleConnections() { d.http.CloseIdleConnections() }
