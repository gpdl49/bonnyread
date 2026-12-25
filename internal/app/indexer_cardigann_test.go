package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/store/ent/indexersession"
)

// syntheticCardigannDefinition is a project-authored v11 definition for a
// synthetic private tracker with a post login (ACQ-121).
const syntheticCardigannDefinition = `---
id: synthsite
name: Synthetic Site
description: Synthetic tracker for tests
language: en-US
type: private
encoding: UTF-8
links:
  - https://synthsite.invalid/
caps:
  categorymappings:
    - {id: 1, cat: Movies, desc: Movies}
    - {id: 2, cat: TV, desc: TV}
  modes:
    search: [q]
    movie-search: [q, imdbid]
    tv-search: [q, season, ep]
settings:
  - {name: username, type: text, label: Username}
  - {name: password, type: password, label: Password}
login:
  path: login
  method: post
  inputs:
    user: "{{ .Config.username }}"
    pass: "{{ .Config.password }}"
  error:
    - selector: div.error
  test:
    path: browse
    selector: a.logout
search:
  paths:
    - path: browse
  inputs:
    q: "{{ .Keywords }}"
    cat: "{{ join .Categories \",\" }}"
  rows:
    selector: table.results tr.row
  fields:
    category:
      selector: td.cat
    title:
      selector: td.name a
    details:
      selector: td.name a
      attribute: href
    download:
      selector: a.dl
      attribute: href
    size:
      selector: td.size
    seeders:
      selector: td.seeders
    leechers:
      selector: td.leechers
    date:
      text: "1 hour ago"
    downloadvolumefactor:
      text: 1
    uploadvolumefactor:
      text: 1
`

type syntheticTracker struct {
	mu       sync.Mutex
	logins   int
	searches []string
}

func (s *syntheticTracker) handler(t *testing.T) http.Handler {
	const session = "synthetic-session-cookie-value"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		authed := false
		if c, err := r.Cookie("sid"); err == nil && c.Value == session {
			authed = true
		}
		switch r.URL.Path {
		case "/login":
			s.logins++
			if r.ParseForm() != nil || r.PostForm.Get("user") != "synthetic-user" || r.PostForm.Get("pass") != "synthetic-password-1" {
				_, _ = w.Write([]byte(`<html><body><div class="error">Bad login</div></body></html>`))
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: session, Path: "/"})
			http.Redirect(w, r, "/browse", http.StatusFound)
		case "/browse":
			if !authed {
				http.Redirect(w, r, "/login", http.StatusFound)
				return
			}
			s.searches = append(s.searches, r.URL.RawQuery)
			fmt.Fprint(w, `<html><body><a class="logout" href="/logout">Log out</a><table class="results">
<tr class="row"><td class="cat">1</td><td class="name"><a href="/details/1">Synthetic Movie 2026 1080p WEB-DL x264-GRP</a></td>
<td><a class="dl" href="/dl/1.torrent">DL</a></td><td class="size">1.5 GB</td><td class="seeders">12</td><td class="leechers">3</td></tr>
<tr class="row"><td class="cat">2</td><td class="name"><a href="/details/2">Synthetic Show S01E02 720p HDTV x264-GRP</a></td>
<td><a class="dl" href="/dl/2.torrent">DL</a></td><td class="size">700 MB</td><td class="seeders">4</td><td class="leechers">1</td></tr>
</table></body></html>`)
		case "/dl/1.torrent":
			if !authed {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte("d8:announce30:http://tracker.invalid/announce4:infod4:name5:synthee"))
		default:
			t.Errorf("unexpected synthetic tracker request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
}

func TestCardigannIndexerSearchRSSAndGrab(t *testing.T) {
	app := openIndexerTestApp(t)
	ctx := t.Context()
	tracker := &syntheticTracker{}
	site := httptest.NewServer(tracker.handler(t))
	defer site.Close()

	feedRow, err := app.store.EnsureDefaultDefinitionFeed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pin := feed.Pin{Commit: strings.Repeat("d", 40), Tree: strings.Repeat("e", 40)}
	def := feed.Validate("synthsite", []byte(syntheticCardigannDefinition), feed.DefaultSchemaVersion)
	if !def.Valid {
		t.Fatalf("synthetic definition invalid: %+v", def.Issues)
	}
	if _, err := app.store.StageDefinitionSet(ctx, feedRow.ID, pin, []feed.Definition{def}); err != nil {
		t.Fatal(err)
	}
	if _, err := app.store.ActivateDefinitionSet(ctx, feedRow.ID, pin.Commit); err != nil {
		t.Fatal(err)
	}

	handler, err := httpapi.New(app, "http://127.0.0.1:7979")
	if err != nil {
		t.Fatal(err)
	}
	login, err := app.Login(ctx, "test-owner", "synthetic indexer test password")
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string, status int, headers ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://127.0.0.1:7979"+path, strings.NewReader(body))
		req.Header.Set("Origin", "http://127.0.0.1:7979")
		req.AddCookie(&http.Cookie{Name: "bonnyread_session", Value: login.Token})
		req.Header.Set("Content-Type", "application/json")
		if method == http.MethodPatch {
			req.Header.Set("Content-Type", "application/merge-patch+json")
		}
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status || strings.Contains(rec.Body.String(), "synthetic-password-1") {
			t.Fatalf("%s %s: status %d (wanted %d), response %s", method, path, rec.Code, status, rec.Body)
		}
		return rec
	}
	call("POST", "/api/v1/indexers", `{"name":"No definition","driver":"cardigann","baseUrl":"http://127.0.0.1:1"}`, 400)
	call("POST", "/api/v1/indexers", `{"name":"Newznab with definition","driver":"newznab","baseUrl":"http://127.0.0.1:1","definitionId":"synthsite"}`, 400)
	created := call("POST", "/api/v1/indexers", fmt.Sprintf(`{"name":"Synthetic Cardigann","driver":"cardigann","baseUrl":%q,
		"definitionId":"synthsite","definitionSettings":{"username":"synthetic-user","password":"synthetic-password-1"},"movieCategories":[2000]}`, site.URL+"/"), 201)
	var resource struct {
		ID                    string   `json:"id"`
		Protocol              string   `json:"protocol"`
		DefinitionID          string   `json:"definitionId"`
		DefinitionSettingsSet []string `json:"definitionSettingsSet"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &resource); err != nil {
		t.Fatal(err)
	}
	if resource.Protocol != "torrent" || resource.DefinitionID != "synthsite" || strings.Join(resource.DefinitionSettingsSet, ",") != "password,username" {
		t.Fatalf("created = %s", created.Body)
	}
	row, err := app.store.Catalog.Indexer.Query().Where(indexer.IDEQ(resource.ID)).WithState().Only(ctx)
	if err != nil {
		t.Fatal(err)
	}

	caps, err := app.indexerCaps(ctx, row, "interactive", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(caps.Modes["movie"]) == 0 || len(caps.Modes["tv"]) == 0 || !acquisition.MatchesCategory([]int{2000}, acquisition.ExpandCategories(row.MovieCategories, caps)) {
		t.Fatalf("caps = %+v", caps)
	}

	client, err := app.outboundIndexer(ctx, row, "interactive")
	if err != nil {
		t.Fatal(err)
	}
	categories := acquisition.ExpandCategories(row.MovieCategories, caps)
	query := acquisition.MovieQueries(acquisition.Movie{Title: "Synthetic Movie", Year: 2026}, caps, row.SearchParameters, categories)[0]
	releases, _, err := app.indexerPages(ctx, row, client, "interactive", caps, query, categories, nil)
	client.CloseIdleConnections()
	if err != nil {
		t.Fatal(err)
	}
	if len(releases) != 1 || releases[0].Title != "Synthetic Movie 2026 1080p WEB-DL x264-GRP" || releases[0].Size <= 0 ||
		releases[0].Protocol != "torrent" || !strings.HasSuffix(releases[0].Download, "/dl/1.torrent") {
		t.Fatalf("releases = %+v", releases)
	}
	tracker.mu.Lock()
	logins, searches := tracker.logins, len(tracker.searches)
	tracker.mu.Unlock()
	if logins != 1 || searches == 0 {
		t.Fatalf("logins = %d, searches = %d", logins, searches)
	}
	session, err := app.store.Catalog.IndexerSession.Query().Where(indexersession.IndexerIDEQ(row.ID)).Only(ctx)
	if err != nil || len(session.Cookies) == 0 {
		t.Fatalf("session = %+v, %v", session, err)
	}

	// RSS reuses the stored session: no second login.
	row, _ = app.store.Catalog.Indexer.Query().Where(indexer.IDEQ(resource.ID)).WithState().Only(ctx)
	recent, _, err := app.pollIndexerRSS(ctx, row)
	if err != nil || len(recent) == 0 {
		t.Fatalf("rss = %d releases, %v", len(recent), err)
	}
	payload, err := app.fetchIndexerPayload(ctx, row, releases[0].Download, true)
	if err != nil || !strings.HasPrefix(string(payload), "d8:announce") {
		t.Fatalf("grab = %q, %v", payload, err)
	}
	tracker.mu.Lock()
	logins = tracker.logins
	tracker.mu.Unlock()
	if logins != 1 {
		t.Fatalf("logins after RSS and grab = %d", logins)
	}

	// New credentials drop the stored session.
	tag := call("GET", "/api/v1/indexers/"+row.ID, "", 200).Header().Get("ETag")
	call("PATCH", "/api/v1/indexers/"+row.ID, `{"definitionSettings":{"username":"synthetic-user","password":"other-password-2"}}`, 200, "If-Match", tag)
	if n, err := app.store.Catalog.IndexerSession.Query().Where(indexersession.IndexerIDEQ(row.ID)).Count(ctx); err != nil || n != 0 {
		t.Fatalf("sessions after credential change = %d, %v", n, err)
	}
}
