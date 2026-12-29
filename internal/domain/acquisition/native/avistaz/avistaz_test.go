package avistaz

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native"
)

// Fixture-only: see testdata/README.md.

type memorySession struct {
	mu      sync.Mutex
	session native.Session
	ok      bool
	saves   int
}

func (m *memorySession) Load(context.Context) (native.Session, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.session, m.ok, nil
}

func (m *memorySession) Save(_ context.Context, s native.Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.session, m.ok = s, true
	m.saves++
	return nil
}

type site struct {
	srv        *httptest.Server
	logins     int
	valid      string // the token the site accepts
	password   string
	lastQuery  url.Values
	issueToken string
}

func newSite(t *testing.T) *site {
	s := &site{valid: "T1", issueToken: "T1", password: "secret"}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/jackett/auth" && r.Method == http.MethodPost:
			s.logins++
			if r.PostFormValue("username") != "ana" || r.PostFormValue("password") != s.password || r.PostFormValue("pid") != "PID" {
				io.WriteString(w, `{"message":"Invalid credentials"}`)
				return
			}
			io.WriteString(w, `{"token":"`+s.issueToken+`","expiry":3600}`)
		case r.URL.Path == "/api/v1/jackett/torrents":
			if r.Header.Get("Authorization") != "Bearer "+s.valid {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			s.lastQuery = r.URL.Query()
			data, err := os.ReadFile("testdata/torrents.json")
			if err != nil {
				t.Fatal(err)
			}
			w.Write([]byte(strings.ReplaceAll(string(data), "{{server}}", s.srv.URL)))
		case strings.HasPrefix(r.URL.Path, "/rss/download/"):
			io.WriteString(w, "d4:infodee")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *site) tracker(t *testing.T, session native.SessionStore) native.Tracker {
	base, _ := url.Parse(s.srv.URL + "/")
	tracker, err := PrivateHD.New(native.Config{Base: base, Settings: map[string]string{"username": "ana", "password": "secret", "pid": "PID"},
		HTTP: s.srv.Client(), Session: session})
	if err != nil {
		t.Fatal(err)
	}
	return tracker
}

func TestQueryLogsInOnceAndMapsReleases(t *testing.T) {
	s := newSite(t)
	session := &memorySession{}
	tracker := s.tracker(t, session)
	page, err := tracker.Query(context.Background(), url.Values{"t": {"movie"}, "imdbid": {"1234567"}}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if s.lastQuery.Get("imdb") != "tt1234567" || s.lastQuery.Get("type") != "1" || s.lastQuery.Get("in") != "1" {
		t.Fatalf("query = %v", s.lastQuery)
	}
	if page.Count != 4 || len(page.Releases) != 2 {
		t.Fatalf("page = %#v", page)
	}
	r := page.Releases[0]
	if r.GUID != s.srv.URL+"/torrent/31-example-film" || r.Size != 8000000000 ||
		!r.PublishedAt.Equal(time.Date(2025, 6, 1, 12, 30, 0, 0, time.UTC)) || len(r.Categories) != 2 || r.Categories[1] != 2040 {
		t.Fatalf("release = %#v", r)
	}
	want := map[string]string{"seeders": "9", "peers": "10", "grabs": "30", "imdbid": "1234567", "tmdbid": "555",
		"infohash": "abcdef0123456789abcdef0123456789abcdef01", "downloadvolumefactor": "0", "uploadvolumefactor": "2"}
	for name, value := range want {
		if r.Attributes[name] != value {
			t.Errorf("attribute %s = %q, want %q", name, r.Attributes[name], value)
		}
	}
	tv := page.Releases[1]
	if tv.Categories[1] != 5040 || tv.Attributes["tvdbid"] != "77" || tv.Attributes["downloadvolumefactor"] != "1" {
		t.Errorf("tv release = %#v", tv)
	}
	if _, err := tracker.Query(context.Background(), url.Values{"t": {"search"}}, 0, 100); err != nil {
		t.Fatal(err)
	}
	if s.logins != 1 || session.saves != 1 || session.session.Token != "T1" || session.session.Expires.Before(time.Now().Add(50*time.Minute)) {
		t.Fatalf("logins = %d, session = %+v", s.logins, session)
	}
	// Another tracker (another node) reuses the stored token.
	if _, err := s.tracker(t, session).Query(context.Background(), url.Values{"t": {"search"}}, 0, 100); err != nil || s.logins != 1 {
		t.Fatalf("stored token not reused: logins %d, %v", s.logins, err)
	}
	if data, err := tracker.Fetch(context.Background(), r.Download); err != nil || string(data) != "d4:infodee" {
		t.Fatalf("fetch = %q, %v", data, err)
	}
}

func TestExpiredTokenLogsInAgain(t *testing.T) {
	s := newSite(t)
	session := &memorySession{session: native.Session{Token: "OLD"}, ok: true}
	tracker := s.tracker(t, session)
	if _, err := tracker.Query(context.Background(), url.Values{"t": {"search"}}, 0, 100); err != nil {
		t.Fatal(err)
	}
	if s.logins != 1 || session.session.Token != "T1" {
		t.Fatalf("logins = %d, token %q", s.logins, session.session.Token)
	}
}

func TestBadCredentials(t *testing.T) {
	s := newSite(t)
	s.password = "other"
	var requestErr *acquisition.RequestError
	if err := s.tracker(t, nil).Test(context.Background()); !errors.As(err, &requestErr) || requestErr.Class != "auth" {
		t.Fatalf("err = %v", err)
	}
	// A token the site never accepts fails after one fresh login.
	s.password, s.issueToken = "secret", "NEVER"
	if _, err := s.tracker(t, nil).Query(context.Background(), url.Values{"t": {"search"}}, 0, 100); !errors.As(err, &requestErr) || requestErr.Class != "auth" {
		t.Fatalf("rejected token err = %v", err)
	}
}

func TestParams(t *testing.T) {
	params, ok := Params(native.ParseCriteria(url.Values{"t": {"tvsearch"}, "tvdbid": {"9"}, "season": {"1"}, "ep": {"2"}}))
	if !ok || params.Get("type") != "2" || params.Get("tvdb") != "9" || params.Get("season") != "1" || params.Get("episode") != "2" {
		t.Fatalf("params = %v", params)
	}
	if _, ok := Params(native.ParseCriteria(url.Values{"t": {"tvsearch"}, "q": {"x"}, "season": {"2024"}, "ep": {"03/07"}})); ok {
		t.Fatal("daily query accepted")
	}
}

func TestFamilyDrivers(t *testing.T) {
	for _, d := range []*native.Driver{&AvistaZ, &CinemaZ, &PrivateHD, &AnimeZ} {
		if d.New == nil || d.Delay() != 6*time.Second || len(d.Hosts) != 1 || !strings.Contains(d.BaseURL, d.Hosts[0]) {
			t.Errorf("%s: %+v", d.ID, d)
		}
	}
}
