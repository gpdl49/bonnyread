package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/fixture"
)

// Adopting a real copy of a movie beside the monitored metadata fixture
// movie that aliases its TMDb id is allowed, as in the browser suite: the
// fixture keeps its fixture: metadata id in the catalog (RDM-005).
func TestAdoptBesideTheMonitoredFixtureMovie(t *testing.T) {
	ctx := t.Context()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := func(rel string) string { return filepath.Join(base, rel) }
	for _, dir := range []string{"downloads", "library", "existing", "existing/arrival", "existing/duplicate", "existing/local", "existing/plex"} {
		if err := os.Mkdir(path(dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	video, err := os.ReadFile("../platform/fixture/lantern-harbor.mp4")
	if err != nil {
		t.Fatal(err)
	}
	const mainMedia = "existing/arrival/Arrival.2016.2160p.mp4"
	files := map[string][]byte{
		"owner":                      []byte("fixture testing password"),
		mainMedia:                    video,
		"existing/arrival/movie.nfo": []byte(`<movie><title>Lantern Harbor</title><year>2024</year><uniqueid type="tmdb" default="true">987654321</uniqueid></movie>`),
		"existing/arrival/Arrival.2016.2160p.en.srt": []byte("1\n00:00:01,000 --> 00:00:02,000\nHello\n"),
		"existing/arrival/poster.jpg":                []byte("fixture poster"),
		"existing/duplicate/Arrival (2016).mp4":      video,
		"existing/duplicate/movie.nfo":               []byte(`<movie><uniqueid type="imdb">tt2543164</uniqueid></movie>`),
		"existing/local/Local.Movie.1999.720p.mp4":   video,
		"existing/plex/Another.Movie.2004.mp4":       video,
		"existing/plex/.plexmatch":                   []byte("Title: Another Movie\nYear: 2004\nIMDbId: 0395177\n"),
		"downloads/downloading.mp4":                  video,
		"existing/unreadable.mp4":                    video,
	}
	before := make(map[string]os.FileInfo)
	for rel, contents := range files {
		if err := os.WriteFile(path(rel), contents, 0444); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path(rel))
		if err != nil {
			t.Fatal(err)
		}
		before[rel] = info
	}
	if err := os.Chmod(path("owner"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path("existing/unreadable.mp4"), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path("downloads"), path("existing/linked-downloads")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path("downloads/downloading.mp4"), path("existing/download-alias.mp4")); err != nil {
		t.Fatal(err)
	}

	provider := httptest.NewUnstartedServer(nil)
	origin := &url.URL{Scheme: "http", Host: provider.Listener.Addr().String()}
	provider.Config.Handler = fixture.HTTP(origin, "fixture-key")
	provider.Start()
	t.Cleanup(provider.Close)

	config := Config{
		StateDir: path("state"), DownloadDir: path("downloads"), LibraryDir: path("library"),
		AdoptionRoots: []string{path("existing")},
		IndexerOrigin: origin.String(), IndexerKey: "fixture-key",
		NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader-key",
		OwnerName: "fixture-owner", OwnerPasswordFile: path("owner"),
	}
	core, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.Close() })
	handler, err := httpapi.New(core, "https://bonnyread.example")
	if err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	calls := 0
	request := func(route string, body any, status int) []byte {
		t.Helper()
		var raw []byte
		var err error
		if body != nil {
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/"+route, bytes.NewReader(raw))
		r.Header.Set("Origin", "https://bonnyread.example")
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		calls++
		r.Header.Set("Idempotency-Key", fmt.Sprintf("test-%s-%d", strings.ReplaceAll(route, "/", "-"), calls))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s got %d, want %d: %s", route, w.Code, status, w.Body)
		}
		if route == "auth/login" {
			cookie = w.Result().Cookies()[0]
		}
		return w.Body.Bytes()
	}
	const scanRoute, confirmRoute = "library/adoption/scan", "library/adoption/confirm"
	request(scanRoute, nil, 401)
	request(confirmRoute, gen.LibraryAdoptionConfirmation{CandidateId: "bogus", Title: "Movie", Year: 2004, Slot: "1080p"}, 401)
	request("auth/login", map[string]string{"username": "fixture-owner", "password": "fixture testing password"}, 204)

	request("items", map[string]string{"metadataId": "fixture:lantern-harbor"}, 201)
	var result gen.LibraryAdoptionScan
	if err := json.Unmarshal(request("library/adoption/scan", nil, 200), &result); err != nil {
		t.Fatal(err)
	}
	adopted := false
	for _, c := range result.Candidates {
		if strings.Contains(c.Path, "Arrival.2016") {
			request("library/adoption/confirm", gen.LibraryAdoptionConfirmation{CandidateId: c.Id, Title: "Lantern Harbor", Year: 2024, Slot: c.Slot}, 200)
			adopted = true
		}
	}
	if !adopted {
		t.Fatal("the Lantern Harbor copy was not a candidate")
	}
	// Monitoring the fixture again is still idempotent.
	request("items", map[string]string{"metadataId": "fixture:lantern-harbor"}, 201)
}
