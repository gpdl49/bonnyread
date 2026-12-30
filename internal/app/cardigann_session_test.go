package app

// Shared Cardigann sessions and the captcha flow against synthetic sites
// (ACQ-118, ACQ-120, ACQ-122). Definitions and pages are project-authored.

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersession"
)

const dunlinDefinition = `id: dunlin
name: Dunlin
type: private
links:
  - https://dunlin.invalid/
settings:
  - {name: username, type: text, label: User}
  - {name: password, type: password, label: Pass}
caps:
  categorymappings:
    - {id: 7, cat: Movies/HD, desc: "HD"}
  modes:
    search: [q]
    movie-search: [q]
login:
  method: form
  path: login.php
  form: form#signin
  inputs:
    username: '{{ .Config.username }}'
    password: '{{ .Config.password }}'
  error:
    - selector: div.bad
  captcha:
    type: image
    selector: img.captcha
    input: code
  test:
    path: home
    selector: a[href="/logout"]
search:
  paths:
    - path: browse
  rows:
    selector: 'table.list tr.row'
  fields:
    category: {selector: td.cat, attribute: data-cat}
    title: {selector: a.name}
    details: {selector: a.name, attribute: href}
    download: {selector: a.get, attribute: href}
    size: {selector: td.size}
    magnet: {selector: a.mag, attribute: href}
`

const syntheticBrowse = `<html><body><a href="/logout">Logout</a><table class="list">
<tr class="row"><td class="cat" data-cat="7"></td><td><a class="name" href="details.php?id=1">Lantern.Harbor.2024.1080p.WEB-DL.H264-Dunlin</a></td>
<td><a class="get" href="dl/1.torrent">dl</a><a class="mag" href="magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&amp;tr=http%3A%2F%2Ft.invalid%2Fpk-secret%2Fannounce">m</a></td><td class="size">1.5 GB</td></tr></table></body></html>`

var syntheticCaptchaPNG = []byte("\x89PNG\r\n\x1a\n synthetic captcha")

// sessionSite is a synthetic tracker. Login issues a new session token each
// time, so tests can tell which login a request uses.
type sessionSite struct {
	*httptest.Server
	captcha  bool
	logins   atomic.Int32
	searches atomic.Int32
	mu       sync.Mutex
	tokens   map[string]bool
}

func newSessionSite(t *testing.T, captcha bool) *sessionSite {
	s := &sessionSite{captcha: captcha, tokens: map[string]bool{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func (s *sessionSite) authenticated(r *http.Request) bool {
	c, err := r.Cookie("sess")
	s.mu.Lock()
	defer s.mu.Unlock()
	return err == nil && s.tokens[c.Value]
}

func (s *sessionSite) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/login.php":
		img := ""
		if s.captcha {
			img = `<img class="captcha" src="c.png">`
		}
		w.Write([]byte(`<form id="signin" action="take.php" method="post"><input type="hidden" name="csrf" value="t1">
<input name="username"><input type="password" name="password">` + img + `</form>`))
	case "/c.png":
		http.SetCookie(w, &http.Cookie{Name: "cap", Value: "k1", Path: "/"})
		w.Write(syntheticCaptchaPNG)
	case "/take.php":
		time.Sleep(50 * time.Millisecond) // widen the race between nodes
		if r.PostFormValue("password") != sandpiperPassword {
			w.Write([]byte(`<div class="bad">Wrong password</div>`))
			return
		}
		if s.captcha {
			if c, err := r.Cookie("cap"); err != nil || c.Value != "k1" || r.PostFormValue("code") != "WREN" {
				w.Write([]byte(`<div class="bad">Wrong code</div>`))
				return
			}
		}
		token := strings.Repeat("s", int(s.logins.Add(1)))
		s.mu.Lock()
		s.tokens[token] = true
		s.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "sess", Value: token, Path: "/"})
		http.Redirect(w, r, "/home", http.StatusFound)
	case "/home", "/browse":
		if !s.authenticated(r) {
			http.Redirect(w, r, "/login.php", http.StatusFound)
			return
		}
		if r.URL.Path == "/home" {
			w.Write([]byte(`<a href="/logout">Logout</a>`))
			return
		}
		s.searches.Add(1)
		w.Write([]byte(syntheticBrowse))
	default:
		http.NotFound(w, r)
	}
}

func createSessionIndexer(t *testing.T, app *App, site *sessionSite, password string) gen.Indexer {
	t.Helper()
	id := "dunlin"
	settings := map[string]string{"username": "ana", "password": password}
	row, _, err := app.CreateIndexer(t.Context(), gen.IndexerCreate{Name: "Dunlin", Driver: "cardigann",
		BaseUrl: site.URL + "/", DefinitionId: &id, Settings: &settings})
	if err != nil {
		var p *httpapi.Problem
		if errors.As(err, &p) {
			t.Fatalf("%s: %s %+v", p.Code, p.Detail, p.Errors)
		}
		t.Fatal(err)
	}
	return row
}

func cardigannSearch(t *testing.T, app *App, id string) (int, error) {
	t.Helper()
	page, err := cardigannQuery(t, app, id)
	for _, r := range page.Releases {
		if _, ok := r.Attributes["magneturl"]; ok || strings.Contains(fmt.Sprint(r), "pk-secret") {
			t.Errorf("release exposes the magnet passkey: %+v", r)
		}
	}
	return len(page.Releases), err
}

func cardigannQuery(t *testing.T, app *App, id string) (acquisition.Page, error) {
	t.Helper()
	row, err := managed.ReadIndexer(t.Context(), app.store.Catalog, id)
	if err != nil {
		t.Fatal(err)
	}
	driver, err := app.managed.OutboundIndexer(t.Context(), row, "interactive")
	if err != nil {
		t.Fatal(err)
	}
	defer driver.CloseIdleConnections()
	return driver.Query(t.Context(), acquisition.RecentQuery(nil), 0, 100)
}

func TestCardigannSharedSessionSingleFlight(t *testing.T) {
	app := openIndexerTestApp(t)
	storeTestDefinitions(t, app, map[string]string{"dunlin.yml": dunlinDefinition})
	site := newSessionSite(t, false)
	created := createSessionIndexer(t, app, site, sandpiperPassword)
	id := created.Id.String()

	// Concurrent requests, each with its own client as on separate nodes,
	// log in once and share the session (ACQ-120).
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for range 6 {
		wg.Go(func() {
			n, err := cardigannSearch(t, app, id)
			if err == nil && n != 1 {
				err = errors.New("missing release")
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if site.logins.Load() != 1 || site.searches.Load() != 6 {
		t.Fatalf("logins=%d searches=%d", site.logins.Load(), site.searches.Load())
	}
	// The session is in the database: a fresh client (a restart) reuses it.
	if _, err := cardigannSearch(t, app, id); err != nil || site.logins.Load() != 1 {
		t.Fatalf("after restart: logins=%d err=%v", site.logins.Load(), err)
	}
	stored, err := app.store.Catalog.IndexerSession.Query().Where(indexersession.IndexerIDEQ(id)).Only(t.Context())
	if err != nil || len(stored.Cookies) != 1 || stored.Cookies[0].Name != "sess" || stored.ObtainedBy != "login" ||
		stored.Cookies[0].Expires <= time.Now().Add(29*24*time.Hour).UnixMilli() {
		t.Fatalf("stored session = %+v, %v", stored, err)
	}
	// An expired session on the site triggers one shared re-login.
	site.mu.Lock()
	site.tokens = map[string]bool{}
	site.mu.Unlock()
	if _, err := cardigannSearch(t, app, id); err != nil || site.logins.Load() != 2 {
		t.Fatalf("after site expiry: logins=%d err=%v", site.logins.Load(), err)
	}
	// New credentials start a new session.
	_, tag, err := app.GetIndexer(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	other := map[string]string{"username": "ana", "password": sandpiperPassword + " "}
	if _, _, err := app.UpdateIndexer(t.Context(), id, tag, gen.IndexerUpdate{Settings: &other}); err != nil {
		t.Fatal(err)
	}
	if _, err := cardigannSearch(t, app, id); err == nil {
		t.Fatal("the changed password should fail to log in")
	}
	_, tag, err = app.GetIndexer(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.DeleteIndexer(t.Context(), id, tag); err != nil {
		t.Fatal(err)
	}
	if n, err := app.store.Catalog.IndexerSession.Query().Count(t.Context()); err != nil || n != 0 {
		t.Fatalf("sessions after delete = %d, %v", n, err)
	}
}

func TestCardigannCaptchaFlow(t *testing.T) {
	app := openIndexerTestApp(t)
	storeTestDefinitions(t, app, map[string]string{"dunlin.yml": dunlinDefinition})
	site := newSessionSite(t, true)
	created := createSessionIndexer(t, app, site, sandpiperPassword)
	id := created.Id.String()
	var problem *httpapi.Problem

	if _, err := app.GetIndexerCaptcha(t.Context(), id); !errors.As(err, &problem) || problem.Status != 404 {
		t.Fatalf("captcha before login = %v", err)
	}
	// Testing the indexer logs in and finds the captcha (ACQ-122).
	if _, _, err := app.TestIndexer(t.Context(), id); !errors.As(err, &problem) || problem.Code != "captcha_required" {
		t.Fatalf("test = %v", err)
	}
	state := facetState(t, app, id, "interactive")
	if state.State != "needs_user" {
		t.Fatalf("facet = %+v", state)
	}
	captcha, err := app.GetIndexerCaptcha(t.Context(), id)
	if err != nil || !bytes.Equal(captcha.Image, syntheticCaptchaPNG) || captcha.ContentType != "image/png" {
		t.Fatalf("captcha = %+v, %v", captcha, err)
	}
	// While the captcha waits, requests do not log in again.
	_, err = cardigannSearch(t, app, id)
	var needsUser *acquisition.ErrNeedsUser
	if !errors.As(err, &needsUser) || needsUser.ChallengeID == "" || site.logins.Load() != 0 {
		t.Fatalf("search during captcha: logins=%d err=%v", site.logins.Load(), err)
	}
	// A wrong answer is rejected and a new captcha is fetched.
	if _, _, err := app.SolveIndexerCaptcha(t.Context(), id, "nope"); !errors.As(err, &problem) || problem.Code != "captcha_rejected" {
		t.Fatalf("wrong answer = %v", err)
	}
	if _, err := app.GetIndexerCaptcha(t.Context(), id); err != nil {
		t.Fatalf("no new captcha after a wrong answer: %v", err)
	}
	if _, _, err := app.SolveIndexerCaptcha(t.Context(), id, "WREN"); err != nil {
		t.Fatal(err)
	}
	if state := facetState(t, app, id, "interactive"); state.State != "ok" {
		t.Fatalf("facet after the answer = %+v", state)
	}
	if _, err := app.GetIndexerCaptcha(t.Context(), id); !errors.As(err, &problem) || problem.Status != 404 {
		t.Fatalf("captcha after the answer = %v", err)
	}
	if n, err := cardigannSearch(t, app, id); err != nil || n != 1 || site.logins.Load() != 1 {
		t.Fatalf("search after the answer: n=%d logins=%d err=%v", n, site.logins.Load(), err)
	}
}

func facetState(t *testing.T, app *App, id, facet string) acquisition.FacetState {
	t.Helper()
	row, err := managed.ReadIndexer(t.Context(), app.store.Catalog, id)
	if err != nil || row.Edges.State == nil {
		t.Fatalf("indexer state: %v", err)
	}
	return row.Edges.State.Facets[facet]
}
