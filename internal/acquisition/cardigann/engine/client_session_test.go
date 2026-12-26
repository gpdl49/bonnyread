package engine

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"sync"
	"testing"
	"time"
)

const loginForm200 = `<html><body><form id="login" action="login.php" method="post">
<input name="user"><input type="password" name="pass"></form></body></html>`

// expiring is a site whose first sessions are revoked and answered with a
// login page and status 200.
type expiring struct {
	mu            sync.Mutex
	logins, needs int
}

func (e *expiring) live(r *http.Request) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return hasSession(r) && e.logins >= e.needs
}

func (e *expiring) serve(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/login.php" && r.Method == http.MethodPost:
		e.mu.Lock()
		e.logins++
		e.mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "sess", Value: "good", Path: "/"})
		page(w, "welcome")
	case r.URL.Path == "/login.php":
		page(w, loginForm200)
	case r.URL.Path == "/home" && e.live(r):
		page(w, `<a href="/logout">Logout</a>`)
	case r.URL.Path == "/browse" && e.live(r):
		page(w, resultPage)
	case r.URL.Path == "/dl/1.torrent" && e.live(r):
		_, _ = io.WriteString(w, torrentBody)
	case r.URL.Path == "/details" && e.live(r):
		page(w, `<a class="get" href="/dl/1.torrent">dl</a>`)
	default:
		page(w, loginForm200)
	}
}

func TestLoginPageServedWith200(t *testing.T) {
	// The form signal, and login.test alone when the page shows no form.
	definitions := map[string][]string{
		"form": {"\nlogin:\n  method: form\n  path: login.php\n  form: form#login"},
		"test": {"\nlogin:\n  method: post\n  path: login.php", loginTest},
	}
	for name, login := range definitions {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				needs int
				want  error
			}{{2, nil}, {99, ErrAuthFailed}} {
				e := &expiring{needs: 1}
				s := newSite(t, e.serve)
				c := s.client(t, definition(t, append([]string{plainCaps, plainSearch}, login...)...), nil)
				if got := search(t, c); len(got) != 1 {
					t.Fatalf("first search: %+v", got)
				}
				e.needs = tc.needs
				got, err := c.Search(context.Background(), Query{})
				if tc.want == nil && (err != nil || len(got) != 1) || tc.want != nil && !errors.Is(err, tc.want) {
					t.Fatalf("needs %d: %+v, %v", tc.needs, got, err)
				}
				if e.logins != 2 {
					t.Fatalf("logins = %d", e.logins)
				}
			}
		})
	}
}

func TestLoginPageOnDownload(t *testing.T) {
	login := "\nlogin:\n  method: form\n  path: login.php\n  form: form#login"
	for name, download := range map[string]string{
		"direct":   "",
		"selector": "\ndownload:\n  selectors:\n    - {selector: a.get, attribute: href}",
	} {
		t.Run(name, func(t *testing.T) {
			e := &expiring{needs: 1}
			s := newSite(t, e.serve)
			c := s.client(t, definition(t, plainCaps, plainSearch, login, download), nil)
			search(t, c)
			e.needs = 2
			raw := map[string]string{"direct": "dl/1.torrent", "selector": "details"}[name]
			got, err := c.Download(context.Background(), raw)
			if err != nil || string(got.Torrent) != torrentBody || e.logins != 2 {
				t.Fatalf("Download: %+v, %v, logins %d", got, err, e.logins)
			}
		})
	}
}

func TestExpiredCookieNeedsUser(t *testing.T) {
	revoked := false
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/home":
			// The test page still answers: only the search shows the form.
			page(w, `<a href="/logout">Logout</a>`)
		case revoked:
			page(w, loginForm200)
		default:
			page(w, resultPage)
		}
	})
	def := definition(t, plainCaps, plainSearch, `
settings:
  - {name: cookie, type: text}
login:
  method: cookie
  form: form#login`, loginTest)
	c := s.client(t, def, map[string]string{"cookie": "sess=good"})
	search(t, c)
	revoked = true
	if _, err := c.Search(context.Background(), Query{}); !errors.Is(err, ErrNeedsUser) {
		t.Fatalf("err = %v", err)
	}
}

// An empty result with a live session is not an expiry.
func TestEmptySearchKeepsSession(t *testing.T) {
	logins := 0
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login.php":
			logins++
		case "/home":
			page(w, `<a href="/logout">Logout</a>`)
		default:
			page(w, `<form><input name="q"></form><table class="list"></table>`)
		}
	})
	c := s.client(t, definition(t, plainCaps, plainSearch, "\nlogin:\n  method: form\n  path: home\n  form: form", loginTest), nil)
	c.SetCookies(nil, fixedNow)
	got, err := c.Search(context.Background(), Query{})
	if err != nil || len(got) != 0 || logins != 0 || len(s.requests("/browse")) != 1 {
		t.Fatalf("%+v, %v, logins %d", got, err, logins)
	}
}

func TestRequestDelay(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { page(w, resultPage) })
	def := definition(t, "requestDelay: 2.5", plainCaps, plainSearch)
	if def.RequestDelay() != 2500*time.Millisecond {
		t.Fatalf("delay = %v", def.RequestDelay())
	}
	c := s.client(t, def, nil)
	now := fixedNow
	c.Now = func() time.Time { return now }
	var waits []time.Duration
	c.Sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		now = now.Add(d)
		return nil
	}
	search(t, c)
	search(t, c)
	now = now.Add(time.Second)
	search(t, c)
	now = now.Add(time.Minute)
	search(t, c)
	if want := []time.Duration{2500 * time.Millisecond, 1500 * time.Millisecond}; !reflect.DeepEqual(waits, want) {
		t.Fatalf("waits = %v", waits)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Sleep = sleep
	if _, err := c.Search(ctx, Query{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wait: %v", err)
	}
}

func TestDownloadBeforePathSelector(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/t/details":
			page(w, `<a class="thank" href="thanks?id=5">thanks</a><a class="get" href="/dl/1.torrent">dl</a>`)
		case "/t/bare":
			page(w, `<a class="get" href="/dl/1.torrent">dl</a>`)
		case "/dl/1.torrent":
			_, _ = io.WriteString(w, torrentBody)
		case "/t/thanks/":
			page(w, "ok")
		default:
			http.NotFound(w, r)
		}
	})
	c := s.client(t, definition(t, plainCaps, plainSearch, `
download:
  before:
    pathselector:
      selector: a.thank
      attribute: href
      filters:
        - {name: replace, args: ["thanks", "thanks/"]}
    method: post
    inputs: {ok: "1"}
  selectors:
    - {selector: a.get, attribute: href}`), nil)
	for _, raw := range []string{"t/details", "t/bare"} {
		if got, err := c.Download(context.Background(), raw); err != nil || string(got.Torrent) != torrentBody {
			t.Fatalf("%s: %+v, %v", raw, got, err)
		}
	}
	before := s.one(t, "/t/thanks/")
	if want := (url.Values{"ok": {"1"}}); before.Method != http.MethodPost || before.RawQuery != "id=5" || !reflect.DeepEqual(before.form(t), want) {
		t.Fatalf("before: %+v", before)
	}
}
