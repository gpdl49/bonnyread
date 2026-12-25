package v11

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/httpx"
)

const siteCaps = `
caps:
  categorymappings:
    - {id: 1, cat: TV/HD, desc: "TV"}
    - {id: 2, cat: Movies/HD, desc: "Movies", default: true}
    - {id: "3", cat: TV/Anime, desc: "Anime"}
  modes:
    search: [q]
    tv-search: [q, season, ep]
`

const siteSearch = `
search:
  paths:
    - path: browse.php
  inputs:
    q: "{{ .Keywords }}"
    $raw: "{{ range .Categories }}cat[]={{.}}&{{end}}"
    empty: "{{ .Query.IMDBID }}"
  keywordsfilters:
    - name: re_replace
      args: ["\\bS(\\d{2})\\b", "Season $1"]
    - name: tolower
  rows:
    selector: tr.release
  fields:
    category:
      selector: a.cat
      attribute: data-cat
    title:
      selector: a.title
    details:
      selector: a.title
      attribute: href
    download:
      selector: a.dl
      attribute: href
    size:
      selector: td.size
    seeders:
      selector: td.seeds
`

const listing = `<html><body><a href="logout.php">out</a><table>
<tr class="release"><td><a class="cat" data-cat="1">TV</a></td><td><a class="title" href="details.php?id=7">Show S01</a></td>
<td><a class="dl" href="download.php?id=7">dl</a></td><td class="size">1.5 GB</td><td class="seeds">12</td></tr>
</table></body></html>`

const loginForm = `<html><body><form id="search"><input name="nope" value="1"></form>
<form id="login" action="takelogin.php?x=1">
<input type="hidden" name="csrf" value="tok123">
<input type="text" name="user_field" placeholder="Username">
<input type="password" name="pass_field" placeholder="Password">
<input type="checkbox" name="remember" checked><input type="checkbox" name="unchecked" value="1">
<select name="lang"><option value="de">de</option><option value="en" selected>en</option></select>
</form><div id="key" data-key="k-9"></div></body></html>`

type syntheticSite struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string // "METHOD path?query body"
}

func (s *syntheticSite) log() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func (s *syntheticSite) count(prefix string) int {
	n := 0
	for _, r := range s.log() {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func newSyntheticSite(t *testing.T, handler http.HandlerFunc) *syntheticSite {
	t.Helper()
	site := &syntheticSite{}
	site.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		site.mu.Lock()
		site.requests = append(site.requests, fmt.Sprintf("%s %s %s", r.Method, r.URL.RequestURI(), body))
		site.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(site.Close)
	return site
}

func (s *syntheticSite) open(t *testing.T, definition string, settings map[string]string, cookies []*http.Cookie) *Site {
	t.Helper()
	client, err := httpx.New(httpx.Policy{Purpose: "indexer", Host: "127.0.0.1", Class: httpx.AdminConfigured,
		Timeout: 10 * time.Second, MaxResponseBytes: 2 << 20, DisableRetries: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	site, err := NewSite("synthetic", []byte(definition), SiteOptions{
		BaseURL: s.URL, Settings: settings, HTTP: client, Cookies: cookies,
		Now: func() time.Time { return time.Date(2026, time.June, 1, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	return site
}

func loggedInCookie(r *http.Request) bool {
	c, err := r.Cookie("sid")
	return err == nil && c.Value == "good"
}

func wantClass(t *testing.T, err error, class string) *acquisition.RequestError {
	t.Helper()
	var request *acquisition.RequestError
	if !errors.As(err, &request) || request.Class != class {
		t.Fatalf("error = %v, want class %s", err, class)
	}
	return request
}

func checkListing(t *testing.T, site *syntheticSite, releases []acquisition.Release) {
	t.Helper()
	if len(releases) != 1 {
		t.Fatalf("releases = %+v", releases)
	}
	r := releases[0]
	if r.Title != "Show S01" || r.Download != site.URL+"/download.php?id=7" || r.GUID != site.URL+"/details.php?id=7" ||
		r.Size != 1610612736 || !slices.Equal(r.Categories, []int{5040}) || r.Attributes["seeders"] != "12" || r.Protocol != "torrent" {
		t.Fatalf("release = %+v", r)
	}
}

const postLogin = `
id: synthetic
settings:
  - {name: username, type: text}
  - {name: password, type: password}
login:
  method: post
  path: takelogin.php
  cookies: ["js=1"]
  inputs:
    username: "{{ .Config.username }}"
    password: "{{ .Config.password }}"
  error:
    - selector: div.error:contains("bad password")
  test:
    path: index.php
    selector: a[href="logout.php"]
` + siteCaps + siteSearch

func postSite(t *testing.T) *syntheticSite {
	return newSyntheticSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/takelogin.php":
			if r.FormValue("username") != "u" || r.FormValue("password") != "p&w" {
				_, _ = io.WriteString(w, `<div class="error">bad password</div>`)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "good", MaxAge: 3600})
			http.Redirect(w, r, "/index.php", http.StatusFound)
		case "/index.php", "/browse.php":
			if !loggedInCookie(r) {
				http.Redirect(w, r, "/login.php", http.StatusFound)
				return
			}
			_, _ = io.WriteString(w, listing)
		default:
			http.NotFound(w, r)
		}
	})
}

func TestRuntimePostLoginAndSearch(t *testing.T) {
	server := postSite(t)
	settings := map[string]string{"username": "u", "password": "p&w"}
	site := server.open(t, postLogin, settings, nil)
	releases, err := site.Search(context.Background(), Query{Mode: "tv-search", Keywords: "Show", Season: 1, Categories: []int{5000}})
	if err != nil {
		t.Fatal(err)
	}
	checkListing(t, server, releases)
	want := "GET /browse.php?q=show+season+01&cat%5B%5D=1&cat%5B%5D=3 "
	if got := server.log(); got[len(got)-1] != want {
		t.Fatalf("search request = %q", got[len(got)-1])
	}
	cookies := site.Cookies()
	if len(cookies) != 2 || cookies[1].Name != "sid" || cookies[1].Value != "good" || cookies[1].Expires.IsZero() {
		t.Fatalf("cookies = %v", cookies)
	}

	// Persisted cookies avoid another login; an empty query lists recent
	// releases from the default category.
	again := server.open(t, postLogin, settings, cookies)
	logins := server.count("POST /takelogin.php")
	if releases, err = again.Search(context.Background(), Query{Mode: "search"}); err != nil {
		t.Fatal(err)
	}
	checkListing(t, server, releases)
	if server.count("POST /takelogin.php") != logins {
		t.Fatal("logged in again despite cookies")
	}
	if got := server.log(); got[len(got)-1] != "GET /browse.php?cat%5B%5D=2 " {
		t.Fatalf("recent request = %q", got[len(got)-1])
	}

	// A stale session is redirected to the login page and renewed once.
	stale := server.open(t, postLogin, settings, []*http.Cookie{{Name: "sid", Value: "old"}})
	if releases, err = stale.Search(context.Background(), Query{}); err != nil {
		t.Fatal(err)
	}
	checkListing(t, server, releases)
	if server.count("POST /takelogin.php") != logins+1 {
		t.Fatal("stale session did not log in once")
	}
}

func TestRuntimeLoginError(t *testing.T) {
	server := postSite(t)
	site := server.open(t, postLogin, map[string]string{"username": "u", "password": "wrong"}, nil)
	_, err := site.Search(context.Background(), Query{})
	wantClass(t, err, "auth")
	if server.count("GET /browse.php") != 0 {
		t.Fatal("searched after a failed login")
	}
}

func TestRuntimeFormLogin(t *testing.T) {
	const definition = `
id: synthetic
settings:
  - {name: username, type: text}
  - {name: password, type: password}
login:
  method: form
  path: login.php
  form: form#login
  selectors: true
  inputs:
    input[placeholder="Username"]: "{{ .Config.username }}"
    input[placeholder="Password"]: "{{ .Config.password }}"
  selectorinputs:
    apikey:
      selector: div#key
      attribute: data-key
  getselectorinputs:
    t:
      selector: input[name="csrf"]
      attribute: value
  test:
    path: index.php
    selector: a[href="logout.php"]
` + siteCaps + siteSearch
	server := newSyntheticSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login.php":
			http.SetCookie(w, &http.Cookie{Name: "pre", Value: "1"})
			_, _ = io.WriteString(w, loginForm)
		case "/takelogin.php":
			_, err := r.Cookie("pre")
			ok := err == nil && r.URL.Query().Get("x") == "1" && r.URL.Query().Get("t") == "tok123"
			for name, value := range map[string]string{"csrf": "tok123", "user_field": "u", "pass_field": "p", "remember": "on", "lang": "en", "apikey": "k-9", "unchecked": "", "nope": ""} {
				ok = ok && r.PostFormValue(name) == value
			}
			if ok {
				http.SetCookie(w, &http.Cookie{Name: "sid", Value: "good"})
			}
			_, _ = io.WriteString(w, "<p>done</p>")
		default:
			if !loggedInCookie(r) {
				_, _ = io.WriteString(w, "<p>guest</p>")
				return
			}
			_, _ = io.WriteString(w, listing)
		}
	})
	site := server.open(t, definition, map[string]string{"username": "u", "password": "p"}, nil)
	releases, err := site.Search(context.Background(), Query{})
	if err != nil {
		t.Fatal(err, server.log())
	}
	checkListing(t, server, releases)
}

func TestRuntimeCaptchaUnsupported(t *testing.T) {
	const definition = `
id: synthetic
login:
  method: form
  path: login.php
  form: form#login
  captcha: {type: image, selector: img.captcha, input: code}
` + siteCaps + siteSearch
	server := newSyntheticSite(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `<form id="login"><img class="captcha" src="c.png"></form>`)
	})
	wantClass(t, server.open(t, definition, nil, nil).Login(context.Background()), "auth")
}

func TestRuntimeCookieAndGetLogin(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/check.php" && r.URL.Query().Get("key") == "good" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "good"})
		}
		if r.URL.Path != "/check.php" && !loggedInCookie(r) {
			_, _ = io.WriteString(w, `<form><input type="password"></form>`)
			return
		}
		_, _ = io.WriteString(w, listing)
	}
	for name, login := range map[string]string{
		"cookie": `
login:
  method: cookie
  inputs:
    cookie: "{{ .Config.secret }}"
  test:
    path: index.php
    selector: a[href="logout.php"]
`,
		"get": `
login:
  method: get
  path: check.php
  inputs:
    key: "{{ .Config.secret }}"
  test:
    path: index.php
    selector: a[href="logout.php"]
`,
	} {
		t.Run(name, func(t *testing.T) {
			definition := "id: synthetic\nsettings:\n  - {name: secret, type: text}\n" + login + siteCaps + siteSearch
			secret, wrong := "good", "bad"
			if name == "cookie" {
				secret, wrong = "Cookie: sid=good; lang=en", "sid=bad"
			}
			server := newSyntheticSite(t, handler)
			releases, err := server.open(t, definition, map[string]string{"secret": secret}, nil).Search(context.Background(), Query{})
			if err != nil {
				t.Fatal(err)
			}
			checkListing(t, server, releases)
			_, err = server.open(t, definition, map[string]string{"secret": wrong}, nil).Search(context.Background(), Query{})
			wantClass(t, err, "auth")
		})
	}
}

func TestRuntimeJSONAPIKey(t *testing.T) {
	const definition = `
id: synthetic
settings:
  - {name: apikey, type: text}
  - {name: freeleech, type: checkbox, default: false}
  - {name: sort, type: select, default: seeders, options: {seeders: s}}
` + siteCaps + `
search:
  headers:
    Authorization: ["Bearer {{ .Config.apikey }}"]
  paths:
    - path: api/torrents
      method: post
      response: {type: json, noResultsMessage: "nothing found"}
  inputs:
    api_token: "{{ .Config.apikey }}"
    name: "{{ .Keywords }}"
    type: "{{ .Query.Type }}"
    season: "{{ .Query.Season }}"
    ep: "{{ .Query.Ep }}"
    imdb: "{{ .Query.IMDBIDShort }}"
    free: "{{ if .Config.freeleech }}1{{ else }}{{ end }}"
    sort: "{{ .Config.sort }}"
  rows:
    selector: data
  fields:
    category:
      selector: cat
    title:
      selector: name
    download:
      selector: magnet
    date:
      selector: added
`
	server := newSyntheticSite(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer key" || r.PostFormValue("api_token") != "key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.PostFormValue("name") == "nope" {
			_, _ = io.WriteString(w, `{"message":"nothing found"}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"cat":"3","name":"Anime","magnet":"magnet:?xt=urn:btih:0123456789012345678901234567890123456789","added":"1700000000"}]}`)
	})
	site := server.open(t, definition, map[string]string{"apikey": "key"}, nil)
	releases, err := site.Search(context.Background(), Query{Mode: "tv-search", Keywords: "a b", Season: 2, Episode: 3, IMDBID: "tt0000001"})
	if err != nil {
		t.Fatal(err)
	}
	if len(releases) != 1 || !slices.Equal(releases[0].Categories, []int{5070}) || releases[0].PublishedAt.Unix() != 1700000000 {
		t.Fatalf("releases = %+v", releases)
	}
	want := "POST /api/torrents api_token=key&name=a+b+S02E03&type=tvsearch&season=2&ep=3&imdb=0000001&sort=seeders"
	if got := server.log()[0]; got != want {
		t.Fatalf("request = %q", got)
	}
	payload, magnet, err := site.Download(context.Background(), releases[0].Download)
	if err != nil || payload != nil || magnet != releases[0].Download {
		t.Fatal(payload, magnet, err)
	}
	if releases, err = site.Search(context.Background(), Query{Keywords: "nope"}); err != nil || len(releases) != 0 {
		t.Fatal(releases, err)
	}
	_, err = server.open(t, definition, map[string]string{"apikey": "no"}, nil).Search(context.Background(), Query{})
	wantClass(t, err, "auth")
}

func TestRuntimePathsAndCaps(t *testing.T) {
	const definition = `
id: synthetic
encoding: windows-1251
requestDelay: 0.05
` + siteCaps + `
search:
  paths:
    - path: "{{ if .Keywords }}s/{{ re_replace .Keywords \"\\s+\" \"-\" }}/{{ .Keywords }}{{ else }}recent{{ end }}"
      categories: [2]
    - path: tv
      categories: [1]
    - path: other
      categories: ["!", 2]
  rows:
    selector: tr
  fields:
    title:
      selector: a
    download:
      selector: a
      attribute: href
`
	server := newSyntheticSite(t, func(w http.ResponseWriter, _ *http.Request) {
		// "Ы" in windows-1251.
		_, _ = w.Write([]byte("<table><tr><td><a href=\"/f.torrent\">\xdb</a></td></tr></table>"))
	})
	site := server.open(t, definition, nil, nil)
	releases, err := site.Search(context.Background(), Query{Keywords: "Ы x/y?", Categories: []int{2040}})
	if err != nil {
		t.Fatal(err)
	}
	if len(releases) != 1 || releases[0].Title != "Ы" {
		t.Fatalf("releases = %+v", releases)
	}
	if got := server.log(); len(got) != 1 || got[0] != "GET /s/%DB-x%2Fy%3F/%DB+x%2Fy%3F " {
		t.Fatalf("requests = %q", got)
	}
	start := time.Now()
	if _, err := site.Search(context.Background(), Query{Categories: []int{5040}}); err != nil {
		t.Fatal(err)
	}
	if got := server.log(); len(got) != 3 || got[1] != "GET /tv " || got[2] != "GET /other " || time.Since(start) < 50*time.Millisecond {
		t.Fatalf("requests = %q after %s", got, time.Since(start))
	}
	if site.RequestDelay() != 50*time.Millisecond {
		t.Fatal(site.RequestDelay())
	}
	caps := site.Caps()
	if caps.MaxPage != 100 || !slices.Equal(caps.Modes["tv-search"], []string{"q", "season", "ep"}) || len(caps.Categories) != 2 ||
		caps.Categories[0].ID != 2000 || caps.Categories[0].Children[0].ID != 2040 || len(caps.Categories[1].Children) != 2 {
		t.Fatalf("caps = %+v", caps)
	}
}

const downloadDefinition = `
id: synthetic
links:
  - http://mirror.invalid/
settings:
  - {name: link, type: select, default: download.php, options: {download.php: d}}
login:
  method: cookie
  inputs:
    cookie: sid=good
  test:
    selector: a[href="logout.php"]
    path: index.php
` + siteCaps + siteSearch

func TestRuntimeDownloadSelectors(t *testing.T) {
	const torrent = "d4:infod4:name1:aee"
	definition := downloadDefinition + `
download:
  before:
    path: thanks.php
    method: post
    inputs:
      id: "{{ .DownloadUri.Query.id }}"
  selectors:
    - selector: a.absent
      attribute: href
    - selector: a.offsite
      attribute: href
    - selector: a[href^="{{ .Config.link }}"]
      attribute: href
`
	server := newSyntheticSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.php", "/thanks.php":
			_, _ = io.WriteString(w, listing)
		case "/details.php":
			_, _ = io.WriteString(w, `<a href="logout.php">o</a><a class="offsite" href="http://elsewhere.invalid/x">e</a><a href="download.php?id=7">d</a>`)
		case "/download.php":
			http.Redirect(w, r, "/file.torrent", http.StatusFound)
		case "/file.torrent":
			_, _ = io.WriteString(w, torrent)
		case "/magnet.php":
			w.Header().Set("Location", "magnet:?xt=urn:btih:abc")
			w.WriteHeader(http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	})
	site := server.open(t, definition, nil, nil)
	payload, magnet, err := site.Download(context.Background(), server.URL+"/details.php?id=7")
	if err != nil || magnet != "" || string(payload) != torrent {
		t.Fatal(string(payload), magnet, err, server.log())
	}
	if server.count("POST /thanks.php id=7") != 1 {
		t.Fatal(server.log())
	}
	_, _, err = site.Download(context.Background(), "http://elsewhere.invalid/details.php")
	wantClass(t, err, "definition")

	plain := server.open(t, downloadDefinition, nil, nil)
	if _, magnet, err = plain.Download(context.Background(), "magnet.php"); err != nil || magnet != "magnet:?xt=urn:btih:abc" {
		t.Fatal(magnet, err)
	}
}

func TestRuntimeDownloadInfohash(t *testing.T) {
	definition := downloadDefinition + `
download:
  infohash:
    hash:
      selector: a[href^="magnet:"]
      attribute: href
      filters:
        - name: regexp
          args: "([A-Fa-f0-9]{40})"
    title:
      selector: h1
`
	server := newSyntheticSite(t, func(w http.ResponseWriter, r *http.Request) {
		// The first visit to the details page finds the session ended.
		if r.URL.Path == "/details.php" && !strings.Contains(r.Header.Get("Cookie"), "sid=good") {
			_, _ = io.WriteString(w, `<form><input type="password"></form>`)
			return
		}
		_, _ = io.WriteString(w, `<a href="logout.php">o</a><h1>A Title</h1><a href="magnet:?xt=urn:btih:ABCDEF0123456789ABCDEF0123456789ABCDEF01&amp;tr=x">m</a>`)
	})
	site := server.open(t, definition, nil, []*http.Cookie{{Name: "sid", Value: "expired"}})
	payload, magnet, err := site.Download(context.Background(), "details.php")
	if err != nil || payload != nil || magnet != "magnet:?xt=urn:btih:ABCDEF0123456789ABCDEF0123456789ABCDEF01&dn=A+Title" {
		t.Fatal(payload, magnet, err, server.log())
	}
}

func TestRuntimeErrorClasses(t *testing.T) {
	var status int
	var page string
	server := newSyntheticSite(t, func(w http.ResponseWriter, _ *http.Request) {
		if status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "120")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, page)
	})
	site := server.open(t, "id: synthetic\n"+siteCaps+siteSearch, nil, nil)
	search := func() error {
		_, err := site.Search(context.Background(), Query{})
		return err
	}
	status = http.StatusTooManyRequests
	if retry := wantClass(t, search(), "rate_limited").RetryAt; time.Until(retry) < time.Minute || time.Until(retry) > 3*time.Minute {
		t.Fatal(retry)
	}
	status = http.StatusInternalServerError
	wantClass(t, search(), "transient")
	status = http.StatusForbidden
	wantClass(t, search(), "auth")
	// Selectors that no longer fit a live response are definition errors:
	// HTML rows that do not group, and a JSON rows path that is gone.
	status, page = http.StatusOK, listing
	broken := server.open(t, "id: synthetic\n"+siteCaps+strings.Replace(siteSearch, "selector: tr.release", "selector: tr.release\n    after: 1", 1), nil, nil)
	_, err := broken.Search(context.Background(), Query{})
	wantClass(t, err, "definition")
	page = `{"renamed":[]}`
	gone := server.open(t, `
search:
  paths:
    - path: api
      response: {type: json}
  rows: {selector: data}
  fields:
    title: {selector: name}
    download: {selector: link}
`, nil, nil)
	_, err = gone.Search(context.Background(), Query{})
	wantClass(t, err, "definition")

	server.Close()
	wantClass(t, search(), "transient")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := site.Search(ctx, Query{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestNewSiteRejects(t *testing.T) {
	client, err := httpx.New(httpx.Policy{Purpose: "indexer", Host: "site.invalid", Class: httpx.AdminConfigured})
	if err != nil {
		t.Fatal(err)
	}
	valid := "id: synthetic\n" + siteCaps + siteSearch
	for name, tc := range map[string]struct{ base, definition string }{
		"credentials": {"http://u:p@site.invalid/", valid},
		"query":       {"http://site.invalid/?a=1", valid},
		"scheme":      {"file:///etc", valid},
		"yaml":        {"http://site.invalid/", "a: ["},
		"template":    {"http://site.invalid/", strings.Replace(valid, `"{{ .Keywords }}"`, `"{{ .Keywords "`, 1)},
		"xml":         {"http://site.invalid/", strings.Replace(valid, "path: browse.php", "path: browse.php\n      response: {type: xml}", 1)},
		"selector":    {"http://site.invalid/", strings.Replace(valid, "selector: a.title", "selector: a:hover", 1)},
		"method":      {"http://site.invalid/", valid + "login:\n  method: oauth\n"},
	} {
		_, err := NewSite("synthetic", []byte(tc.definition), SiteOptions{BaseURL: tc.base, HTTP: client})
		var request *acquisition.RequestError
		if !errors.As(err, &request) || request.Class != "definition" {
			t.Errorf("%s: %v", name, err)
		}
	}
}
