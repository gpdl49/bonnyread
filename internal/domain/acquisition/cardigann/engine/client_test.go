package engine

// Synthetic tracker sites for the runtime client. The definitions and pages are
// project-authored; none is taken from a real tracker.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
)

var fixedNow = time.Date(2026, time.March, 10, 12, 0, 0, 0, time.UTC)

const plainCaps = `
caps:
  categorymappings:
    - {id: 7, cat: Movies/HD, desc: "HD"}
    - {id: 8, cat: TV/HD, desc: "Series"}
    - {id: 9, cat: Movies/SD, desc: "SD"}
  modes:
    search: [q]
    tv-search: [q, season, ep, rid]
    movie-search: [q, imdbid]
`

const plainSearch = `
search:
  paths:
    - path: browse
  inputs:
    q: '{{ .Keywords }}'
  rows:
    selector: 'table.list tr.row'
  fields:
    category:
      selector: td.cat
      attribute: data-cat
    title:
      selector: a.name
    details:
      selector: a.name
      attribute: href
    download:
      selector: a.get
      attribute: href
    size:
      selector: td.size
    date:
      selector: td.date
    seeders:
      selector: td.seeds
`

const resultPage = `<html><body><a href="/logout">Logout</a><table class="list">
<tr class="row"><td class="cat" data-cat="7"></td><td><a class="name" href="details.php?id=1">Plover Film 1080p</a></td>
<td><a class="get" href="dl/1.torrent">dl</a></td><td class="size">1.5 GB</td><td class="date">1772359200</td><td class="seeds">12</td></tr>
</table></body></html>`

const userSettings = `
settings:
  - {name: username, type: text, label: User}
  - {name: password, type: password, label: Pass}
`

func definition(t *testing.T, blocks ...string) *Definition {
	t.Helper()
	body := "id: plover\nname: Plover\nlinks:\n  - https://plover.invalid/\n" + strings.Join(blocks, "\n")
	def, err := Parse("plover.yml", []byte(body))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return def
}

type seenRequest struct {
	Method, Path, RawQuery, Body, Cookie, ContentType string
	Header                                            http.Header
}

func (r seenRequest) form(t *testing.T) url.Values {
	t.Helper()
	v, err := url.ParseQuery(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

type site struct {
	*httptest.Server
	mu   sync.Mutex
	seen []seenRequest
}

func newSite(t *testing.T, handle http.HandlerFunc) *site {
	t.Helper()
	s := &site{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.seen = append(s.seen, seenRequest{r.Method, r.URL.Path, r.URL.RawQuery, string(body),
			r.Header.Get("Cookie"), r.Header.Get("Content-Type"), r.Header.Clone()})
		s.mu.Unlock()
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		handle(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

// requests returns the requests seen for a path.
func (s *site) requests(path string) []seenRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []seenRequest
	for _, r := range s.seen {
		if r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

func (s *site) one(t *testing.T, path string) seenRequest {
	t.Helper()
	got := s.requests(path)
	if len(got) != 1 {
		t.Fatalf("%s: %d requests, want 1", path, len(got))
	}
	return got[0]
}

func (s *site) client(t *testing.T, def *Definition, user map[string]string) *Client {
	t.Helper()
	base, err := url.Parse(s.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	doer := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	c, err := NewClient(def, base, user, doer)
	if err != nil {
		t.Fatal(err)
	}
	c.Now = func() time.Time { return fixedNow }
	return c
}

func page(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, body)
}

func hasSession(r *http.Request) bool {
	c, err := r.Cookie("sess")
	return err == nil && c.Value == "good"
}

func startSession(w http.ResponseWriter, r *http.Request, to string) {
	http.SetCookie(w, &http.Cookie{Name: "sess", Value: "good", Path: "/"})
	http.Redirect(w, r, to, http.StatusFound)
}

// protected serves the pages every login test needs behind a session cookie.
func protected(w http.ResponseWriter, r *http.Request) bool {
	switch r.URL.Path {
	case "/home", "/browse":
		if !hasSession(r) {
			http.Redirect(w, r, "/login.php", http.StatusFound)
			return true
		}
		if r.URL.Path == "/home" {
			page(w, `<a href="/logout">Logout</a>`)
		} else {
			page(w, resultPage)
		}
		return true
	}
	return false
}

const loginTest = `
  test:
    path: home
    selector: 'a[href="/logout"]'
`

func search(t *testing.T, c *Client) []acquisition.Release {
	t.Helper()
	got, err := c.Search(context.Background(), Query{"t": {"search"}, "q": {"plover"}})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	return got
}

func searchErr(c *Client) error {
	_, err := c.Search(context.Background(), Query{"t": {"search"}, "q": {"plover"}})
	return err
}

func TestClientLoginPost(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if protected(w, r) {
			return
		}
		if r.URL.Path == "/login.php" && r.Method == http.MethodPost {
			if r.PostFormValue("user") == "ana" && r.PostFormValue("pass") == "p&ss word" {
				startSession(w, r, "/home")
				return
			}
			page(w, `<div class="bad">Wrong password</div>`)
			return
		}
		page(w, "login")
	})
	def := definition(t, plainCaps, userSettings, `
login:
  method: post
  path: login.php
  inputs:
    user: '{{ .Config.username }}'
    pass: '{{ .Config.password }}'
  error:
    - selector: div.bad`, loginTest, plainSearch)

	c := s.client(t, def, map[string]string{"username": "ana", "password": "p&ss word"})
	if got := search(t, c); len(got) != 1 || got[0].Title != "Plover Film 1080p" {
		t.Fatalf("releases: %+v", got)
	}
	post := s.requests("/login.php")[0]
	if post.Method != "POST" || post.ContentType != "application/x-www-form-urlencoded" {
		t.Fatalf("login request: %+v", post)
	}
	if f := post.form(t); f.Get("user") != "ana" || f.Get("pass") != "p&ss word" {
		t.Fatalf("form: %v", f)
	}
	if got := s.one(t, "/browse"); got.Cookie != "sess=good" {
		t.Fatalf("search cookie = %q", got.Cookie)
	}
	// Inside the trust window the client neither logs in nor tests again.
	search(t, c)
	if len(s.requests("/login.php")) != 1 || len(s.requests("/home")) != 2 {
		t.Fatalf("login=%d test=%d", len(s.requests("/login.php")), len(s.requests("/home")))
	}
	// After the window login.test runs; a valid session is kept.
	c.Now = func() time.Time { return fixedNow.Add(time.Hour) }
	search(t, c)
	if len(s.requests("/login.php")) != 1 || len(s.requests("/home")) != 3 {
		t.Fatalf("after window: login=%d test=%d", len(s.requests("/login.php")), len(s.requests("/home")))
	}

	bad := s.client(t, def, map[string]string{"username": "ana", "password": "nope"})
	if err := searchErr(bad); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("wrong password: %v", err)
	}
}

const formPage = `<html><body>
<form id="search" action="/elsewhere"><input name="q"></form>
<form id="signin" action="takelogin.php" method="post">
<input type="hidden" name="csrf" value="tok-123">
<input type="text" name="username" value="">
<input type="password" name="password">
<input type="checkbox" name="ssl" value="yes">
<input type="checkbox" name="keep" value="1" checked>
<input type="radio" name="lang" value="de">
<input type="submit" name="go" value="Login">
</form>
<span id="nonce" data-value="n-42"></span>
</body></html>`

const formLogin = `
login:
  method: form
  path: login.php
  form: 'form#signin'
  inputs:
    username: '{{ .Config.username }}'
    password: '{{ .Config.password }}'
  selectorinputs:
    nonce:
      selector: 'span#nonce'
      attribute: data-value
  getselectorinputs:
    stamp:
      selector: 'span#nonce'
      attribute: data-value`

func TestClientLoginForm(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if protected(w, r) {
			return
		}
		switch r.URL.Path {
		case "/login.php":
			http.SetCookie(w, &http.Cookie{Name: "pre", Value: "1", Path: "/"})
			page(w, formPage)
		case "/takelogin.php":
			startSession(w, r, "/home")
		default:
			http.NotFound(w, r)
		}
	})
	def := definition(t, plainCaps, userSettings, formLogin, loginTest, plainSearch)
	search(t, s.client(t, def, map[string]string{"username": "ana", "password": "pw"}))

	post := s.one(t, "/takelogin.php")
	want := url.Values{"csrf": {"tok-123"}, "username": {"ana"}, "password": {"pw"}, "keep": {"1"}, "nonce": {"n-42"}}
	if got := post.form(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("form = %v, want %v", got, want)
	}
	// getselectorinputs travel in the query string, not the body.
	if post.Method != "POST" || post.RawQuery != "stamp=n-42" || !strings.Contains(post.Cookie, "pre=1") {
		t.Fatalf("submit: %+v", post)
	}
}

var pngImage = []byte("\x89PNG\r\n\x1a\n synthetic captcha")

func TestClientLoginFormCaptcha(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if protected(w, r) {
			return
		}
		switch r.URL.Path {
		case "/c.png":
			http.SetCookie(w, &http.Cookie{Name: "cap", Value: "k1", Path: "/"})
			w.Write(pngImage)
		case "/takelogin.php":
			if c, err := r.Cookie("cap"); err != nil || c.Value != "k1" || r.PostFormValue("code") != "WREN" {
				page(w, `<div class="bad">Wrong code</div>`)
				return
			}
			startSession(w, r, "/home")
		default:
			page(w, strings.Replace(formPage, "</form>\n<span", `<img class="captcha" src="c.png"></form><span`, 2))
		}
	})
	def := definition(t, plainCaps, userSettings, formLogin+`
  error:
    - selector: div.bad
  captcha:
    type: image
    selector: img.captcha
    input: code`, loginTest, plainSearch)
	c := s.client(t, def, map[string]string{"username": "ana", "password": "pw"})
	err := searchErr(c)
	var captcha *CaptchaError
	if !errors.As(err, &captcha) || !errors.Is(err, ErrNeedsUser) {
		t.Fatalf("err = %v", err)
	}
	if len(s.requests("/takelogin.php")) != 0 {
		t.Fatal("form was submitted despite the captcha")
	}
	got := captcha.Captcha
	if !bytes.Equal(got.Image, pngImage) || got.ContentType != "image/png" || got.Input != "code" ||
		got.Form.Values["csrf"] != "tok-123" || got.Form.Values["username"] != "ana" {
		t.Fatalf("challenge = %+v", got)
	}
	// The challenge survives a restart: a new client restores the cookies.
	cookies := c.Cookies()
	resumed := s.client(t, def, map[string]string{"username": "ana", "password": "pw"})
	resumed.SetCookies(cookies, time.Time{})
	if err := resumed.ResumeLogin(t.Context(), got, "nope"); err == nil {
		t.Fatal("a wrong answer was accepted")
	}
	if err := resumed.ResumeLogin(t.Context(), got, "WREN"); err != nil {
		t.Fatal(err)
	}
	if releases := search(t, resumed); len(releases) != 1 {
		t.Fatalf("releases after the captcha = %+v", releases)
	}
	// An inline data: image needs no request.
	inline := strings.Replace(formPage, "</form>\n<span", `<img class="captcha" src="data:image/png;base64,`+
		base64.StdEncoding.EncodeToString(pngImage)+`"></form><span`, 1)
	s2 := newSite(t, func(w http.ResponseWriter, r *http.Request) { page(w, inline) })
	if err := searchErr(s2.client(t, def, nil)); !errors.As(err, &captcha) || !bytes.Equal(captcha.Captcha.Image, pngImage) {
		t.Fatalf("inline captcha = %v", err)
	}
}

// LoginGate wraps logins, so a caller can share one login across clients.
func TestClientLoginGate(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if protected(w, r) {
			return
		}
		if r.URL.Path == "/login.php" && r.Method == http.MethodPost {
			startSession(w, r, "/home")
			return
		}
		page(w, "login")
	})
	def := definition(t, plainCaps, userSettings, `
login:
  method: post
  path: login.php
  inputs:
    user: '{{ .Config.username }}'`, loginTest, plainSearch)
	first := s.client(t, def, nil)
	var gated int
	first.LoginGate = func(ctx context.Context, login func(context.Context) error) error {
		gated++
		return login(ctx)
	}
	search(t, first)
	// A second client restores the first one's session instead of logging in.
	second := s.client(t, def, nil)
	second.LoginGate = func(ctx context.Context, login func(context.Context) error) error {
		second.SetCookies(first.Cookies(), first.LoggedAt())
		return nil
	}
	search(t, second)
	if gated != 1 || len(s.requests("/login.php")) != 1 {
		t.Fatalf("gated=%d logins=%d", gated, len(s.requests("/login.php")))
	}
}

func TestClientLoginGetAndOneURL(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if protected(w, r) {
			return
		}
		if (r.URL.Path == "/signin" && r.URL.Query().Get("key") == "k 1") || r.URL.Path == "/auto/abc123" {
			startSession(w, r, "/home")
			return
		}
		page(w, "no")
	})
	get := definition(t, plainCaps, `
settings:
  - {name: apikey, type: text, label: Key}
login:
  method: get
  path: signin
  inputs:
    key: '{{ .Config.apikey }}'`, loginTest, plainSearch)
	search(t, s.client(t, get, map[string]string{"apikey": "k 1"}))
	if got := s.one(t, "/signin"); got.Method != "GET" || got.RawQuery != "key=k+1" || got.Body != "" {
		t.Fatalf("get login: %+v", got)
	}

	oneurl := definition(t, plainCaps, `
settings:
  - {name: oneurl, type: text, label: One URL}
login:
  method: oneurl
  path: auto/`, loginTest, plainSearch)
	search(t, s.client(t, oneurl, map[string]string{"oneurl": "abc123"}))
	s.one(t, "/auto/abc123")
}

func TestClientLoginCookie(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if protected(w, r) {
			return
		}
		page(w, `<form>Please sign in</form>`)
	})
	settings := `
settings:
  - {name: cookie, type: text, label: Cookie}
login:
  method: cookie
  inputs:
    cookie: '{{ .Config.cookie }}'`
	def := definition(t, plainCaps, settings, loginTest, plainSearch)

	search(t, s.client(t, def, map[string]string{"cookie": "sess=good; uid=5;"}))
	if got := s.one(t, "/browse").Cookie; !strings.Contains(got, "sess=good") || !strings.Contains(got, "uid=5") {
		t.Fatalf("cookie = %q", got)
	}
	if err := searchErr(s.client(t, def, nil)); !errors.Is(err, ErrNeedsUser) {
		t.Fatalf("empty cookie: %v", err)
	}
	if err := searchErr(s.client(t, def, map[string]string{"cookie": "sess=stale"})); !errors.Is(err, ErrNeedsUser) {
		t.Fatalf("expired cookie: %v", err)
	}
	// A test path that redirects away means logged out, with or without a
	// selector.
	noSelector := definition(t, plainCaps, settings, "\n  test:\n    path: home", plainSearch)
	if err := searchErr(s.client(t, noSelector, map[string]string{"cookie": "sess=stale"})); !errors.Is(err, ErrNeedsUser) {
		t.Fatalf("expired cookie without test selector: %v", err)
	}
}

func TestClientSessionRestore(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { protected(w, r) })
	def := definition(t, plainCaps, `
login:
  method: post
  path: login.php`, loginTest, plainSearch)
	c := s.client(t, def, nil)
	c.SetCookies([]*http.Cookie{{Name: "sess", Value: "good"}}, fixedNow.Add(-time.Minute))
	search(t, c)
	if len(s.requests("/login.php")) != 0 {
		t.Fatal("restored session logged in again")
	}
	if got := c.Cookies(); len(got) != 1 || got[0].Value != "good" {
		t.Fatalf("Cookies = %v", got)
	}
}

func TestClientSearchHTML(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { page(w, resultPage) })
	def := definition(t, plainCaps, `
search:
  headers:
    X-Plover: ['{{ .Config.sitelink }}']
  keywordsfilters:
    - name: re_replace
      args: ['\.', ' ']
  inputs:
    q: '{{ .Keywords }}'
    imdb: '{{ .Query.IMDBID }}'
    $raw: '{{ range .Categories }}c{{.}}=1&{{end}}'
  paths:
    - path: movies/browse
      categories: [7, 9]
    - path: tv/browse
      categories: [8]
  rows:
    selector: 'table.list tr.row'
  fields:
    category:
      selector: td.cat
      attribute: data-cat
    title:
      selector: a.name
    details:
      selector: a.name
      attribute: href
    download:
      selector: a.get
      attribute: href
    size:
      selector: td.size
    date:
      selector: td.date
    seeders:
      selector: td.seeds`)
	c := s.client(t, def, nil)
	got, err := c.Search(context.Background(), Query{"t": {"movie"}, "q": {"plover.film"}, "imdbid": {"0012345"}, "cat": {"2040"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("releases: %+v", got)
	}
	r := got[0]
	if r.Title != "Plover Film 1080p" || !slices.Equal(r.Categories, []int{2040}) || r.Size != 1610612736 ||
		!r.PublishedAt.Equal(time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)) || r.Attributes["seeders"] != "12" {
		t.Fatalf("release: %+v", r)
	}
	// Relative URLs resolve against the response URL.
	if r.Download != s.URL+"/movies/dl/1.torrent" || r.GUID != s.URL+"/movies/details.php?id=1" {
		t.Fatalf("urls: %q %q", r.Download, r.GUID)
	}
	req := s.one(t, "/movies/browse")
	q, err := url.ParseQuery(req.RawQuery)
	if err != nil {
		t.Fatal(err)
	}
	if q.Get("q") != "plover film" || q.Get("imdb") != "tt0012345" || q.Get("c7") != "1" || q.Has("$raw") {
		t.Fatalf("query = %q", req.RawQuery)
	}
	if req.Header.Get("X-Plover") != s.URL+"/" {
		t.Fatalf("header = %q", req.Header.Get("X-Plover"))
	}
	if len(s.requests("/tv/browse")) != 0 {
		t.Fatal("path outside the query categories was searched")
	}
	// A parent category selects both movie paths' site ids and no TV path;
	// no category searches every path and deduplicates by GUID per path.
	reqs, err := def.SearchRequests(c.Base, Query{"cat": {"2000"}}, c.Config, fixedNow)
	if err != nil || len(reqs) != 1 || reqs[0].URL.Path != "/movies/browse" {
		t.Fatalf("parent category: %v %v", reqs, err)
	}
	reqs, err = def.SearchRequests(c.Base, Query{}, c.Config, fixedNow)
	if err != nil || len(reqs) != 2 {
		t.Fatalf("no category: %v %v", reqs, err)
	}
}

func TestClientSearchPostAndTVKeywords(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { page(w, resultPage) })
	def := definition(t, plainCaps, strings.Replace(plainSearch, "- path: browse\n", "- path: browse\n      method: post\n", 1))
	c := s.client(t, def, nil)
	got, err := c.Search(context.Background(), Query{"t": {"tvsearch"}, "q": {"Show"}, "season": {"1"}, "ep": {"2"}})
	if err != nil || len(got) != 1 {
		t.Fatalf("Search: %v %v", got, err)
	}
	req := s.one(t, "/browse")
	if req.Method != "POST" || req.RawQuery != "" || req.form(t).Get("q") != "Show S01E02" {
		t.Fatalf("request: %+v", req)
	}
}

func TestClientSearchJSON(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{
			{"name": "Plover Show S01E01", "link": "/get/9", "cat": 8, "bytes": 1024, "seeds": 3},
			{"name": "Plover Show S01E02", "link": "/get/10", "cat": 99, "bytes": 2048, "seeds": 0},
		}})
	})
	def := definition(t, plainCaps, `
search:
  paths:
    - path: api
      response: {type: json}
  rows:
    selector: items
  fields:
    title: {selector: name}
    download: {selector: link}
    category: {selector: cat}
    size: {selector: bytes}
    seeders: {selector: seeds}`)
	got := search(t, s.client(t, def, nil))
	if len(got) != 2 || got[0].Download != s.URL+"/get/9" || got[0].Size != 1024 ||
		!slices.Equal(got[0].Categories, []int{5040}) || len(got[1].Categories) != 0 {
		t.Fatalf("releases: %+v", got)
	}
}

func TestClientRelogin(t *testing.T) {
	for name, recovers := range map[string]bool{"recovers": true, "fails": false} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			logins := 0
			s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/login.php":
					if r.Method == http.MethodGet {
						page(w, "sign in")
						return
					}
					startSession(w, r, "/home")
					mu.Lock()
					logins++
					mu.Unlock()
				case "/home":
					page(w, `<a href="/logout">Logout</a>`)
				case "/browse":
					mu.Lock()
					n := logins
					mu.Unlock()
					// The first session is already revoked server side.
					if n < 2 || !recovers {
						http.Redirect(w, r, "/login.php", http.StatusFound)
						return
					}
					page(w, resultPage)
				}
			})
			def := definition(t, plainCaps, "\nlogin:\n  method: post\n  path: login.php", loginTest, plainSearch)
			c := s.client(t, def, nil)
			got, err := c.Search(context.Background(), Query{"q": {"plover"}})
			if recovers && (err != nil || len(got) != 1) {
				t.Fatalf("Search: %v %v", got, err)
			}
			if !recovers && !errors.Is(err, ErrAuthFailed) {
				t.Fatalf("err = %v", err)
			}
			if logins != 2 || len(s.requests("/browse")) != 2 {
				t.Fatalf("logins=%d searches=%d", logins, len(s.requests("/browse")))
			}
		})
	}
}

// With followredirect false the redirect to the login page is not followed,
// but still means the session is gone.
func TestClientReloginUnfollowedRedirect(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/browse" {
			http.Redirect(w, r, "/login.php?returnto=browse", http.StatusFound)
			return
		}
		page(w, "ok")
	})
	def := definition(t, plainCaps, "\nlogin:\n  method: post\n  path: login.php",
		strings.Replace(plainSearch, "- path: browse\n", "- path: browse\n      followredirect: false\n", 1))
	if err := searchErr(s.client(t, def, nil)); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("err = %v", err)
	}
	if got := len(s.requests("/browse")); got != 2 {
		t.Fatalf("searches = %d", got)
	}
}

func TestClientFollowRedirect(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/browse" {
			http.Redirect(w, r, "/listing", http.StatusFound)
			return
		}
		page(w, resultPage)
	})
	def := definition(t, plainCaps,
		strings.Replace(plainSearch, "- path: browse\n", "- path: browse\n      followredirect: true\n", 1))
	if got := search(t, s.client(t, def, nil)); len(got) != 1 {
		t.Fatalf("releases: %+v", got)
	}
}

// A search page that shares its path with login.path is not a login wall.
func TestClientSearchOnLoginPath(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			startSession(w, r, "/home")
			return
		}
		page(w, resultPage)
	})
	def := definition(t, plainCaps, "\nlogin:\n  method: post\n  path: index.php", loginTest,
		strings.Replace(plainSearch, "- path: browse", "- path: index.php", 1))
	if got := search(t, s.client(t, def, nil)); len(got) != 1 {
		t.Fatalf("releases: %+v", got)
	}
}

func TestDefinitionCaps(t *testing.T) {
	caps := definition(t, plainCaps, plainSearch).Caps()
	wantModes := map[string][]string{"search": {"q"}, "tv": {"q", "season", "ep"}, "movie": {"q", "imdbid"}}
	if !reflect.DeepEqual(caps.Modes, wantModes) {
		t.Fatalf("modes = %v", caps.Modes)
	}
	want := []acquisition.Category{
		{ID: 2000, Name: "Movies", Children: []acquisition.Category{{ID: 2040, Name: "Movies/HD"}, {ID: 2030, Name: "Movies/SD"}}},
		{ID: 5000, Name: "Tv", Children: []acquisition.Category{{ID: 5040, Name: "TV/HD"}}},
	}
	if !reflect.DeepEqual(caps.Categories, want) {
		t.Fatalf("categories = %+v", caps.Categories)
	}
}

func TestDefinitionConfig(t *testing.T) {
	def := definition(t, plainCaps, `
settings:
  - {name: freeleech, type: checkbox, default: true}
  - {name: strict, type: checkbox, default: false}
  - name: sort
    type: select
    default: added
    options: {added: Added, seeders: Seeders}
  - {name: username, type: text}`, plainSearch)
	base, _ := url.Parse("https://plover.invalid/")
	got := def.Config(base, nil)
	want := map[string]string{"sitelink": "https://plover.invalid/", "freeleech": "True", "strict": "", "sort": "added", "username": ""}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("defaults = %v", got)
	}
	got = def.Config(base, map[string]string{"freeleech": "false", "strict": "true", "sort": "seeders"})
	if got["freeleech"] != "" || got["strict"] != "True" || got["sort"] != "seeders" {
		t.Fatalf("user = %v", got)
	}
	if !slices.Equal(def.Settings[2].Options, []string{"added", "seeders"}) {
		t.Fatalf("options = %v", def.Settings[2].Options)
	}
}

const torrentBody = "d8:announce3:urle"

func TestClientDownload(t *testing.T) {
	const hash = "0123456789abcdef0123456789abcdef01234567"
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/1.torrent", "/real.torrent":
			_, _ = io.WriteString(w, torrentBody)
		case "/dl/magnet":
			w.Header().Set("Location", "magnet:?xt=urn:btih:"+hash)
			w.WriteHeader(http.StatusFound)
		case "/dl/hop":
			http.Redirect(w, r, "/dl/magnet", http.StatusFound)
		case "/dl/moved":
			http.Redirect(w, r, "/real.torrent", http.StatusFound)
		case "/dl/text-magnet":
			_, _ = io.WriteString(w, "magnet:?xt=urn:btih:"+hash+"\n")
		case "/dl/html":
			page(w, "<html>ratio too low</html>")
		case "/details":
			page(w, `<a href="/other">x</a><a class="t" href="/real.torrent?download=1">get</a>
<span class="hash">`+hash+`</span><h1>Plover Film</h1>`)
		case "/nolink":
			page(w, "<p>gone</p>")
		case "/thank":
			page(w, `<a href="/dl/1.torrent?download=thanked">get</a>`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	client := func(download string) *Client {
		return s.client(t, definition(t, plainCaps, plainSearch, download), nil)
	}
	torrent := func(t *testing.T, c *Client, raw string) {
		t.Helper()
		got, err := c.Download(ctx, raw)
		if err != nil || string(got.Torrent) != torrentBody || got.Magnet != "" {
			t.Fatalf("Download(%s) = %+v, %v", raw, got, err)
		}
	}
	magnet := func(t *testing.T, c *Client, raw, want string) {
		t.Helper()
		got, err := c.Download(ctx, raw)
		if err != nil || got.Magnet != want || got.Torrent != nil {
			t.Fatalf("Download(%s) = %+v, %v", raw, got, err)
		}
	}
	wantClass := func(t *testing.T, c *Client, raw, class string) {
		t.Helper()
		_, err := c.Download(ctx, raw)
		var re *acquisition.RequestError
		var de *DefinitionError
		if class == "definition-url" {
			if !errors.As(err, &de) {
				t.Fatalf("Download(%s) err = %v", raw, err)
			}
			return
		}
		if !errors.As(err, &re) || re.Class != class {
			t.Fatalf("Download(%s) err = %v, want %s", raw, err, class)
		}
	}

	plain := client("")
	t.Run("torrent", func(t *testing.T) { torrent(t, plain, s.URL+"/dl/1.torrent") })
	t.Run("redirected torrent", func(t *testing.T) { torrent(t, plain, "dl/moved") })
	t.Run("magnet redirect", func(t *testing.T) { magnet(t, plain, "dl/magnet", "magnet:?xt=urn:btih:"+hash) })
	t.Run("magnet after redirect", func(t *testing.T) { magnet(t, plain, "dl/hop", "magnet:?xt=urn:btih:"+hash) })
	t.Run("magnet body", func(t *testing.T) { magnet(t, plain, "dl/text-magnet", "magnet:?xt=urn:btih:"+hash) })
	t.Run("magnet url", func(t *testing.T) {
		before := len(s.seen)
		magnet(t, plain, "magnet:?xt=urn:btih:"+hash, "magnet:?xt=urn:btih:"+hash)
		if len(s.seen) != before {
			t.Fatal("magnet URL made a request")
		}
	})
	t.Run("not a torrent", func(t *testing.T) { wantClass(t, plain, "dl/html", "definition") })
	t.Run("bad scheme", func(t *testing.T) { wantClass(t, plain, "ftp://plover.invalid/x", "definition-url") })

	selectors := client(`
download:
  selectors:
    - selector: 'a.missing'
      attribute: href
    - selector: 'a[href*="download"]'
      attribute: href`)
	t.Run("selectors", func(t *testing.T) { torrent(t, selectors, "details") })
	t.Run("selectors find nothing", func(t *testing.T) { wantClass(t, selectors, "nolink", "release_unavailable") })

	before := client(`
download:
  before:
    path: thank
    method: post
    inputs:
      id: '{{ .DownloadUri.Query.id }}'
  selectors:
    - selector: 'a[href*="download"]'
      attribute: href
      usebeforeresponse: true`)
	t.Run("before", func(t *testing.T) {
		torrent(t, before, "details?id=55")
		req := s.one(t, "/thank")
		if req.Method != "POST" || req.form(t).Get("id") != "55" {
			t.Fatalf("before: %+v", req)
		}
		last := s.requests("/dl/1.torrent")
		if last[len(last)-1].RawQuery != "download=thanked" {
			t.Fatalf("selector did not read the before response: %+v", last)
		}
	})

	infohash := client(`
download:
  infohash:
    hash:
      selector: span.hash
    title:
      selector: h1`)
	t.Run("infohash", func(t *testing.T) { magnet(t, infohash, "details", "magnet:?xt=urn:btih:"+hash+"&dn=Plover+Film") })
	t.Run("infohash missing", func(t *testing.T) { wantClass(t, infohash, "nolink", "definition") })
}

func TestClientHTTPErrorClasses(t *testing.T) {
	for _, tc := range []struct {
		status int
		class  string
	}{{429, "rate_limited"}, {500, "transient"}, {503, "transient"}, {404, "transient"}} {
		s := newSite(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status) })
		err := searchErr(s.client(t, definition(t, plainCaps, plainSearch), nil))
		var re *acquisition.RequestError
		if !errors.As(err, &re) || re.Class != tc.class {
			t.Fatalf("%d: err = %v", tc.status, err)
		}
		if tc.status == 429 && !re.RetryAt.Equal(fixedNow.Add(time.Hour)) {
			t.Fatalf("RetryAt = %v", re.RetryAt)
		}
	}
}
