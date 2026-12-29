package settingspreview

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

const testKey = "SOURCEKEY-7f3a9c2e"

type reply struct {
	status      int
	body        string
	contentType string
	location    string
}

type upstream struct {
	t       *testing.T
	mu      sync.Mutex
	replies map[string]reply
	seen    []*http.Request
	bodies  [][]byte
}

func loadFixture(t *testing.T, name string) map[string]reply {
	t.Helper()
	data, err := os.ReadFile("../../../testdata/settings-preview/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var paths map[string]json.RawMessage
	if err := json.Unmarshal(data, &paths); err != nil {
		t.Fatal(err)
	}
	out := map[string]reply{}
	for path, raw := range paths {
		out[path] = reply{status: http.StatusOK, body: string(raw)}
	}
	return out
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	u.seen = append(u.seen, r.Clone(context.Background()))
	u.mu.Unlock()
	if r.Header.Get("X-Api-Key") != testKey {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	rep, ok := u.replies[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if rep.location != "" {
		w.Header().Set("Location", rep.location)
	}
	ct := rep.contentType
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(rep.status)
	_, _ = w.Write([]byte(rep.body))
}

func serve(t *testing.T, replies map[string]reply) (*upstream, *Client) {
	t.Helper()
	u := &upstream{t: t, replies: replies}
	server := httptest.NewServer(u)
	t.Cleanup(server.Close)
	client, err := New(server.URL, testKey)
	if err != nil {
		t.Fatal(err)
	}
	return u, client
}

func paths(u *upstream) []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []string
	for _, r := range u.seen {
		out = append(out, r.URL.Path)
	}
	return out
}

func find(p gen.SettingsPreview, endpoint, field string) *gen.SettingsPreviewField {
	for i := range p.Fields {
		if p.Fields[i].Endpoint == endpoint && p.Fields[i].Field == field {
			return &p.Fields[i]
		}
	}
	return nil
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func expect(t *testing.T, p gen.SettingsPreview, endpoint, field string, status gen.SettingsPreviewFieldStatus, target, value string) {
	t.Helper()
	f := find(p, endpoint, field)
	if f == nil {
		t.Errorf("missing field %s %s", endpoint, field)
		return
	}
	if f.Status != status || str(f.Target) != target || str(f.Value) != value {
		t.Errorf("%s %s = (%s, %s, %s), want (%s, %s, %s)", endpoint, field,
			f.Status, str(f.Target), str(f.Value), status, target, value)
	}
}

func TestFixtureVersionsMatchPins(t *testing.T) {
	for name, want := range map[string][2]string{
		"radarr.json": {"Radarr", RadarrVersion},
		"sonarr.json": {"Sonarr", SonarrVersion},
	} {
		var status struct{ AppName, Version string }
		if err := json.Unmarshal([]byte(loadFixture(t, name)[epStatus].body), &status); err != nil {
			t.Fatal(err)
		}
		if status.AppName != want[0] || status.Version != want[1] {
			t.Errorf("%s pins %s %s, want %s %s", name, status.AppName, status.Version, want[0], want[1])
		}
	}
	readme, err := os.ReadFile("../../../testdata/settings-preview/README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{RadarrVersion, SonarrVersion} {
		if !strings.Contains(string(readme), "v"+v) {
			t.Errorf("fixture README does not record tag v%s", v)
		}
	}
}

func TestRadarrFixturePreview(t *testing.T) {
	u, client := serve(t, loadFixture(t, "radarr.json"))
	p, err := client.Preview(context.Background(), gen.Radarr)
	if err != nil {
		t.Fatal(err)
	}
	if p.Source != gen.Radarr || p.Version != RadarrVersion || len(p.Issues) != 0 {
		t.Fatalf("preview header = %s %s %v", p.Source, p.Version, p.Issues)
	}
	expect(t, p, epRootFolder, "[1].path", gen.Mapped, TargetMovieRoot, "/fixture/library/movies")
	expect(t, p, epNaming, "renameMovies", gen.Manual, TargetRenameMovies, "true")
	expect(t, p, epNaming, "standardMovieFormat", gen.Manual, TargetMovieFile, "{Movie Title} ({Release Year})")
	expect(t, p, epNaming, "movieFolderFormat", gen.Manual, TargetMovieFolder, "{Movie Title} ({Release Year})")
	expect(t, p, epNaming, "replaceIllegalCharacters", gen.Manual, TargetReplaceIllegal, "true")
	expect(t, p, epMedia, "copyUsingHardlinks", gen.Manual, TargetHardlinks, "true")
	expect(t, p, epMedia, "importExtraFiles", gen.Manual, TargetImportExtras, "true")
	expect(t, p, epMedia, "extraFileExtensions", gen.Manual, TargetExtraExtensions, "srt,nfo")
	expect(t, p, epMedia, "createEmptyMovieFolders", gen.Unsupported, "<nil>", "<nil>")
	expect(t, p, epQuality, "[1].name", gen.Manual, TargetQualityProfile, "HD")
	expect(t, p, epQuality, "[1].upgradeAllowed", gen.Manual, TargetQualityProfile, "false")
	expect(t, p, epQuality, "[1].items", gen.Manual, TargetQualityProfile, "HDTV-720p")
	expect(t, p, epQuality, "[1].cutoff", gen.Manual, TargetQualityProfile, "HDTV-720p")
	expect(t, p, epDelay, "[1].preferredProtocol", gen.Manual, TargetDelayProfile, "usenet")
	expect(t, p, epDelay, "[1].usenetDelay", gen.Manual, TargetDelayProfile, "0")
	expect(t, p, epDelay, "[1].torrentDelay", gen.Unsupported, "<nil>", "<nil>")
	expect(t, p, epIndexer, "[1].implementation", gen.Mapped, TargetIndexer, "Newznab")
	expect(t, p, epIndexer, "[1].fields.baseUrl", gen.Mapped, TargetIndexerOrigin, "https://indexer.example.invalid")
	expect(t, p, epIndexer, "[1].fields.apiKey", gen.Manual, TargetIndexerKey, "<nil>")
	expect(t, p, epDownload, "[1].implementation", gen.Manual, TargetDownloader, "Sabnzbd")
	expect(t, p, epDownload, "[1].fields.host", gen.Manual, TargetDownloaderAddr, "downloader.example.invalid")
	expect(t, p, epDownload, "[1].fields.apiKey", gen.Manual, TargetDownloaderKey, "<nil>")
	for _, f := range []*gen.SettingsPreviewField{find(p, epIndexer, "[1].fields.apiKey"), find(p, epDownload, "[1].fields.apiKey")} {
		if f == nil || f.RequiresCredential == nil || !*f.RequiresCredential {
			t.Errorf("credential reference %+v must require re-entry", f)
		}
	}
	if got := paths(u); !slices.Equal(got, endpoints) {
		t.Errorf("requests = %v, want %v", got, endpoints)
	}
}

func TestSonarrFixturePreview(t *testing.T) {
	_, client := serve(t, loadFixture(t, "sonarr.json"))
	p, err := client.Preview(context.Background(), gen.Sonarr)
	if err != nil {
		t.Fatal(err)
	}
	if p.Source != gen.Sonarr || p.Version != SonarrVersion || len(p.Issues) != 0 {
		t.Fatalf("preview header = %s %s %v", p.Source, p.Version, p.Issues)
	}
	// Bonnyread has no TV workflow: series-specific settings are unsupported.
	expect(t, p, epRootFolder, "[1].path", gen.Unsupported, "<nil>", "<nil>")
	expect(t, p, epNaming, "standardEpisodeFormat", gen.Unsupported, "<nil>", "<nil>")
	expect(t, p, epNaming, "seasonFolderFormat", gen.Unsupported, "<nil>", "<nil>")
	expect(t, p, epNaming, "renameEpisodes", gen.Unsupported, "<nil>", "<nil>")
	expect(t, p, epMedia, "createEmptySeriesFolders", gen.Unsupported, "<nil>", "<nil>")
	expect(t, p, epQuality, "[1].name", gen.Unsupported, "<nil>", "<nil>")
	expect(t, p, epDelay, "[1].usenetDelay", gen.Unsupported, "<nil>", "<nil>")
	// Shared connection and import settings remain reviewable.
	expect(t, p, epMedia, "copyUsingHardlinks", gen.Manual, TargetHardlinks, "true")
	expect(t, p, epIndexer, "[1].fields.baseUrl", gen.Mapped, TargetIndexerOrigin, "https://indexer.example.invalid")
	expect(t, p, epDownload, "[1].fields.apiKey", gen.Manual, TargetDownloaderKey, "<nil>")
	if find(p, epNaming, "standardMovieFormat") != nil {
		t.Error("Sonarr preview must not invent movie fields")
	}
}

func TestUnsupportedFieldsCarryNoValueOrTarget(t *testing.T) {
	for _, source := range []gen.SettingsSource{gen.Radarr, gen.Sonarr} {
		_, client := serve(t, loadFixture(t, string(source)+".json"))
		p, err := client.Preview(context.Background(), source)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range p.Fields {
			if !f.Status.Valid() {
				t.Errorf("invalid status %q", f.Status)
			}
			if !slices.Contains(endpoints, f.Endpoint) {
				t.Errorf("field endpoint %q is not allowlisted", f.Endpoint)
			}
			if f.Status == gen.Unsupported && (f.Value != nil || f.Target != nil) {
				t.Errorf("unsupported %s %s carries value or target", f.Endpoint, f.Field)
			}
			if f.RequiresCredential != nil && f.Value != nil {
				t.Errorf("credential reference %s %s carries a value", f.Endpoint, f.Field)
			}
		}
	}
}

func TestPreviewIsDeterministic(t *testing.T) {
	replies := loadFixture(t, "radarr.json")
	replies[epRootFolder] = reply{status: 200, body: `[
		{"id":3,"path":"/c","accessible":true},
		{"id":1,"path":"/a","accessible":true},
		{"id":2,"path":"/b","accessible":false}]`}
	_, client := serve(t, replies)
	first, err := client.Preview(context.Background(), gen.Radarr)
	if err != nil {
		t.Fatal(err)
	}
	reordered := loadFixture(t, "radarr.json")
	reordered[epRootFolder] = reply{status: 200, body: `[
		{"accessible":false,"path":"/b","id":2},
		{"id":3,"path":"/c","accessible":true},
		{"path":"/a","id":1,"accessible":true}]`}
	_, client2 := serve(t, reordered)
	for i := 0; i < 3; i++ {
		again, err := client2.Preview(context.Background(), gen.Radarr)
		if err != nil {
			t.Fatal(err)
		}
		a, _ := json.Marshal(first)
		b, _ := json.Marshal(again)
		if string(a) != string(b) {
			t.Fatalf("preview not repeatable:\n%s\n%s", a, b)
		}
	}
	var got []string
	for _, f := range first.Fields {
		if f.Endpoint == epRootFolder {
			got = append(got, f.Field+"="+string(f.Status))
		}
	}
	want := []string{"[1].path=manual", "[2].path=manual", "[3].path=manual"}
	if !slices.Equal(got, want) {
		t.Errorf("root folders = %v, want %v (multiple roots are never auto-mapped)", got, want)
	}
	if empty, _ := json.Marshal(gen.SettingsPreview{}); strings.Contains(string(empty), `"issues":[]`) {
		t.Fatal("sanity: zero preview marshals issues as null")
	}
	if data, _ := json.Marshal(first); !strings.Contains(string(data), `"issues":[]`) {
		t.Errorf("issues must marshal as an empty array: %s", data)
	}
}

func TestRequestsAreAllowlistedReadOnlyGETs(t *testing.T) {
	u, client := serve(t, loadFixture(t, "radarr.json"))
	if _, err := client.Preview(context.Background(), gen.Radarr); err != nil {
		t.Fatal(err)
	}
	for _, r := range u.seen {
		if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.ContentLength > 0 {
			t.Errorf("request %s %s?%s len=%d is not a bare GET", r.Method, r.URL.Path, r.URL.RawQuery, r.ContentLength)
		}
		if !slices.Contains(endpoints, r.URL.Path) {
			t.Errorf("request to non-allowlisted %s", r.URL.Path)
		}
		if r.Header.Get("X-Api-Key") != testKey || strings.Contains(r.URL.String(), testKey) {
			t.Errorf("credential must travel only in the X-Api-Key header")
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected credential headers on %s", r.URL.Path)
		}
		if !strings.HasPrefix(r.Header.Get("Accept"), "application/json") {
			t.Errorf("Accept = %q", r.Header.Get("Accept"))
		}
	}
}

func TestNewRequiresExactOrigin(t *testing.T) {
	bad := []string{
		"", "radarr.local:7878", "ftp://radarr.local", "http://", "http://user:pw@radarr.local",
		"http://@radarr.local", "http://radarr.local/radarr", "http://radarr.local/api/v3",
		"http://radarr.local?apikey=x", "http://radarr.local/?", "http://radarr.local#frag",
		"http://radarr.local#", "http://radarr.local:", "http://:7878", "http://radarr.local:0", "http://radarr.local:99999", "http://radarr.local:abc", "mailto:radarr@x",
	}
	for _, origin := range bad {
		if _, err := New(origin, testKey); err == nil {
			t.Errorf("New(%q) accepted", origin)
		} else if strings.Contains(err.Error(), testKey) || (origin != "" && strings.Contains(err.Error(), origin)) {
			t.Errorf("New(%q) error leaks input: %v", origin, err)
		}
	}
	for _, key := range []string{"", "has space", "line\nbreak", "tab\tkey", "nul\x00", strings.Repeat("k", 257), "ünicode"} {
		if _, err := New("https://radarr.local", key); err == nil {
			t.Errorf("New accepted key %q", key)
		} else if key != "" && strings.Contains(err.Error(), key) {
			t.Errorf("error leaks key: %v", err)
		}
	}
	for _, origin := range []string{"http://radarr.local", "https://radarr.local/", "https://10.0.0.5:7878", "http://[::1]:8989"} {
		c, err := New(origin, testKey)
		if err != nil {
			t.Errorf("New(%q) = %v", origin, err)
			continue
		}
		if c.origin.Path != "" || c.origin.User != nil {
			t.Errorf("origin not normalized: %v", c.origin)
		}
	}
}

func TestTransportVerifiesTLSWithoutProxies(t *testing.T) {
	client, err := New("https://radarr.local", testKey)
	if err != nil {
		t.Fatal(err)
	}
	transport := client.http.Transport.(*http.Transport)
	if transport.Proxy != nil {
		t.Error("environment proxies must be ignored")
	}
	if transport.TLSClientConfig == nil || transport.TLSClientConfig.InsecureSkipVerify {
		t.Error("TLS verification must stay enabled")
	}
	if client.http.CheckRedirect == nil {
		t.Error("redirects must not be followed")
	}

	u := &upstream{t: t, replies: loadFixture(t, "radarr.json")}
	server := httptest.NewTLSServer(u)
	t.Cleanup(server.Close)
	untrusted, err := New(server.URL, testKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := untrusted.Preview(context.Background(), gen.Radarr); !errors.Is(err, ErrUnavailable) {
		t.Errorf("self-signed origin = %v, want ErrUnavailable", err)
	}
	trusted, err := New(server.URL, testKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	trusted.http.Transport.(*http.Transport).TLSClientConfig.RootCAs = pool
	if _, err := trusted.Preview(context.Background(), gen.Radarr); err != nil {
		t.Errorf("trusted TLS preview = %v", err)
	}
}

func TestStatusFailsClosed(t *testing.T) {
	var redirected atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Add(1) }))
	t.Cleanup(elsewhere.Close)
	cases := []struct {
		name   string
		source gen.SettingsSource
		status reply
		key    string
		want   error
	}{
		{"wrong key", gen.Radarr, reply{status: 200, body: `{}`}, "WRONG-KEY", ErrAuth},
		{"forbidden", gen.Radarr, reply{status: 403, body: `{"message":"` + testKey + `"}`}, testKey, ErrAuth},
		{"server error echoes key", gen.Radarr, reply{status: 500, body: testKey}, testKey, ErrUnavailable},
		{"redirect", gen.Radarr, reply{status: 302, location: elsewhere.URL + epStatus}, testKey, ErrUnavailable},
		{"html login page", gen.Radarr, reply{status: 200, body: `<html>`, contentType: "text/html"}, testKey, ErrUnavailable},
		{"malformed json", gen.Radarr, reply{status: 200, body: `{"version":`}, testKey, ErrUnavailable},
		{"newer version", gen.Radarr, reply{status: 200, body: `{"appName":"Radarr","version":"6.4.5.10700"}`}, testKey, ErrUnsupportedVersion},
		{"older version", gen.Sonarr, reply{status: 200, body: `{"appName":"Sonarr","version":"4.0.12.2823"}`}, testKey, ErrUnsupportedVersion},
		{"version prefix", gen.Radarr, reply{status: 200, body: `{"appName":"Radarr","version":"6.4.4"}`}, testKey, ErrUnsupportedVersion},
		{"missing version", gen.Radarr, reply{status: 200, body: `{"appName":"Radarr"}`}, testKey, ErrUnsupportedVersion},
		{"wrong application", gen.Radarr, reply{status: 200, body: `{"appName":"Sonarr","version":"6.4.4.10684"}`}, testKey, ErrUnsupportedVersion},
		{"sonarr for radarr", gen.Radarr, reply{status: 200, body: `{"appName":"Sonarr","version":"4.0.13.2931"}`}, testKey, ErrUnsupportedVersion},
		{"array status", gen.Radarr, reply{status: 200, body: `[]`}, testKey, ErrUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			replies := loadFixture(t, string(tc.source)+".json")
			replies[epStatus] = tc.status
			u := &upstream{t: t, replies: replies}
			server := httptest.NewServer(u)
			defer server.Close()
			client, err := New(server.URL, tc.key)
			if err != nil {
				t.Fatal(err)
			}
			p, err := client.Preview(context.Background(), tc.source)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), server.URL) {
				t.Errorf("error leaks credential or origin: %v", err)
			}
			if p.Fields != nil || p.Issues != nil {
				t.Errorf("failed preview returned data: %+v", p)
			}
			if got := paths(u); !slices.Equal(got, []string{epStatus}) {
				t.Errorf("requests after status failure = %v", got)
			}
		})
	}
	if redirected.Load() != 0 {
		t.Error("redirect was followed")
	}
}

func TestUnreachableOrigin(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	origin := server.URL
	server.Close()
	client, err := New(origin, testKey)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Preview(context.Background(), gen.Radarr)
	if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), origin) {
		t.Errorf("err = %v", err)
	}
}

func TestPartialResults(t *testing.T) {
	replies := loadFixture(t, "radarr.json")
	replies[epIndexer] = reply{status: 503, body: `{"message":"indexer ` + testKey + `"}`}
	replies[epNaming] = reply{status: 200, body: `not json`}
	replies[epQuality] = reply{status: 200, body: `[{"id":1,"name":"A"},{"id":1,"name":"B"}]`}
	replies[epDelay] = reply{status: 200, body: `{"id":1}`}
	replies[epMedia] = reply{status: 200, body: `{"id":1,"copyUsingHardlinks":true}`}
	delete(replies, epDownload)
	_, client := serve(t, replies)
	p, err := client.Preview(context.Background(), gen.Radarr)
	if err != nil {
		t.Fatal(err)
	}
	var issues []string
	for _, i := range p.Issues {
		issues = append(issues, i.Endpoint+" "+i.Code)
	}
	want := []string{
		epNaming + " invalid_response",
		epMedia + " incomplete_record",
		epQuality + " invalid_response",
		epDelay + " invalid_response",
		epIndexer + " unavailable",
		epDownload + " unavailable",
	}
	if !slices.Equal(issues, want) {
		t.Errorf("issues = %v\nwant %v", issues, want)
	}
	expect(t, p, epRootFolder, "[1].path", gen.Mapped, TargetMovieRoot, "/fixture/library/movies")
	expect(t, p, epMedia, "copyUsingHardlinks", gen.Manual, TargetHardlinks, "true")
	for _, f := range p.Fields {
		if f.Endpoint == epNaming || f.Endpoint == epQuality || f.Endpoint == epDelay || f.Endpoint == epIndexer {
			t.Errorf("failed endpoint contributed field %s %s", f.Endpoint, f.Field)
		}
	}
}

func TestPostStatusAuthFailureIsEndpointIssue(t *testing.T) {
	replies := loadFixture(t, "radarr.json")
	replies[epQuality] = reply{status: 401, body: `{"message":"` + testKey + `"}`}
	replies[epIndexer] = reply{status: 403, body: testKey}
	_, client := serve(t, replies)
	p, err := client.Preview(context.Background(), gen.Radarr)
	if err != nil {
		t.Fatalf("post-status auth failure = %v, want partial preview", err)
	}
	var issues []string
	for _, i := range p.Issues {
		issues = append(issues, i.Endpoint+" "+i.Code)
	}
	want := []string{epQuality + " upstream_auth_failed", epIndexer + " upstream_auth_failed"}
	if !slices.Equal(issues, want) {
		t.Errorf("issues = %v, want %v", issues, want)
	}
	for _, f := range p.Fields {
		if f.Endpoint == epQuality || f.Endpoint == epIndexer {
			t.Errorf("auth-failed endpoint contributed %s %s", f.Endpoint, f.Field)
		}
	}
	expect(t, p, epRootFolder, "[1].path", gen.Mapped, TargetMovieRoot, "/fixture/library/movies")
	expect(t, p, epDelay, "[1].usenetDelay", gen.Manual, TargetDelayProfile, "0")
	expect(t, p, epDownload, "[1].fields.apiKey", gen.Manual, TargetDownloaderKey, "<nil>")
	data, _ := json.Marshal(p)
	if strings.Contains(string(data), testKey) {
		t.Error("preview leaks the credential echoed by the auth failure")
	}
}

func TestDeadlineKeepsCompletedFields(t *testing.T) {
	replies := loadFixture(t, "radarr.json")
	provider := &upstream{t: t, replies: replies}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == epNaming {
			<-r.Context().Done()
			return
		}
		provider.ServeHTTP(w, r)
	}))
	defer server.Close()
	client, err := New(server.URL, testKey)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	preview, err := client.Preview(ctx, gen.Radarr)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, preview, epRootFolder, "[1].path", gen.Mapped, TargetMovieRoot, "/fixture/library/movies")
	if len(preview.Issues) != 6 || preview.Issues[0].Endpoint != epNaming || preview.Issues[0].Code != IssueUnavailable {
		t.Fatalf("unexpected timeout issues: %+v", preview.Issues)
	}
}

func TestCanceledContext(t *testing.T) {
	_, client := serve(t, loadFixture(t, "radarr.json"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.Preview(ctx, gen.Radarr); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestUnknownSource(t *testing.T) {
	u, client := serve(t, loadFixture(t, "radarr.json"))
	if _, err := client.Preview(context.Background(), gen.SettingsSource("lidarr")); err == nil ||
		errors.Is(err, ErrAuth) || errors.Is(err, ErrUnavailable) || errors.Is(err, ErrUnsupportedVersion) {
		t.Errorf("err = %v", err)
	}
	if len(u.seen) != 0 {
		t.Error("unknown source contacted upstream")
	}
}

func TestOversizedResponse(t *testing.T) {
	replies := loadFixture(t, "radarr.json")
	replies[epRootFolder] = reply{status: 200, body: `[` + strings.Repeat(" ", maxResponse) + `]`}
	_, client := serve(t, replies)
	p, err := client.Preview(context.Background(), gen.Radarr)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Issues) != 1 || p.Issues[0].Endpoint != epRootFolder || p.Issues[0].Code != IssueInvalidResponse {
		t.Errorf("issues = %v", p.Issues)
	}
}

func TestTruncatesLargeCollections(t *testing.T) {
	var roots []string
	for i := maxItems + 5; i >= 1; i-- {
		roots = append(roots, fmt.Sprintf(`{"id":%d,"path":"/r/%d","accessible":true}`, i, i))
	}
	replies := loadFixture(t, "radarr.json")
	replies[epRootFolder] = reply{status: 200, body: "[" + strings.Join(roots, ",") + "]"}
	_, client := serve(t, replies)
	p, err := client.Preview(context.Background(), gen.Radarr)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, f := range p.Fields {
		if f.Endpoint == epRootFolder {
			count++
		}
	}
	if count != maxItems || find(p, epRootFolder, "[1].path") == nil || find(p, epRootFolder, fmt.Sprintf("[%d].path", maxItems+1)) != nil {
		t.Errorf("kept %d root folders, want lowest %d ids", count, maxItems)
	}
	if len(p.Issues) != 1 || p.Issues[0].Code != IssueTruncated {
		t.Errorf("issues = %v", p.Issues)
	}
}
