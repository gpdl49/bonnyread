package plugins

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
)

var hostGuest struct {
	once sync.Once
	wasm []byte
	err  error
}

// buildHostGuest builds testdata/hostguest, a nested module that uses the
// guest SDK, once per test binary.
func buildHostGuest(t *testing.T) []byte {
	t.Helper()
	hostGuest.once.Do(func() {
		dir, err := os.MkdirTemp("", "hostguest")
		if err != nil {
			hostGuest.err = err
			return
		}
		path := filepath.Join(dir, "hostguest.wasm")
		cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-buildmode=c-shared", "-o", path, ".")
		cmd.Dir = filepath.Join("testdata", "hostguest")
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=-mod=mod")
		if output, err := cmd.CombinedOutput(); err != nil {
			hostGuest.err = &buildError{err, string(output)}
			return
		}
		hostGuest.wasm, hostGuest.err = os.ReadFile(path)
		_ = os.RemoveAll(dir)
	})
	if hostGuest.err != nil {
		t.Fatal(hostGuest.err)
	}
	return hostGuest.wasm
}

type buildError struct {
	err    error
	output string
}

func (e *buildError) Error() string { return e.err.Error() + "\n" + e.output }

func testHost(t *testing.T) *Host {
	t.Helper()
	host, err := NewHost(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	return host
}

func guestCall(t *testing.T, i *Instance, req string) (json.RawMessage, error) {
	t.Helper()
	return i.Call(t.Context(), "bonny_host", json.RawMessage(req))
}

func wantGuestError(t *testing.T, err error, contains string) {
	t.Helper()
	var guestErr *GuestError
	if !errors.As(err, &guestErr) || !strings.Contains(guestErr.Message, contains) {
		t.Fatalf("want guest error containing %q, got %v", contains, err)
	}
}

type logCapture struct {
	mu    sync.Mutex
	lines []string
}

func (l *logCapture) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, string(p))
	return len(p), nil
}

type session struct{ value json.RawMessage }

func (s *session) Get(context.Context) (json.RawMessage, error)   { return s.value, nil }
func (s *session) Set(_ context.Context, v json.RawMessage) error { s.value = v; return nil }
func noRedirectClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func zipOf(t *testing.T, name, body string) []byte { return zipFiles(t, map[string]string{name: body}) }
func manifestWith(kind bundle.Kind, caps bundle.Capabilities, hosts ...string) bundle.Manifest {
	return bundle.Manifest{ID: "test.host", Kind: kind, Capabilities: &caps, Hosts: hosts}
}

func zipFiles(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(body))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestHostFunctions(t *testing.T) {
	wasm := buildHostGuest(t)
	host := testHost(t)

	var cookieSeen bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hello":
			if r.Header.Get("X-Test") != "1" {
				http.Error(w, "missing header", 400)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "abc", Path: "/"})
			_, _ = w.Write([]byte("hi"))
		case "/cookie":
			c, err := r.Cookie("sid")
			cookieSeen = err == nil && c.Value == "abc"
			_, _ = w.Write([]byte("ok"))
		case "/redirect-in":
			http.Redirect(w, r, "/hello", http.StatusFound)
		case "/redirect-out":
			http.Redirect(w, r, "http://other.invalid/", http.StatusFound)
		case "/large":
			_, _ = w.Write(bytes.Repeat([]byte("z"), 2048))
		}
	}))
	t.Cleanup(server.Close)

	logs := &logCapture{}
	kv := NewMemoryKV()
	sess := &session{}
	caps := bundle.Capabilities{
		HTTP:     &bundle.HTTP{Hosts: []string{"127.0.0.1"}, MaxResponseBytes: 1024},
		KV:       &bundle.KV{QuotaKB: 1},
		Archives: true,
	}
	env := &Env{
		ConfigID: "cfg-1",
		ParseRelease: func(kind, title string) (any, error) {
			if kind != "tv" || title != "Show.Name.S01E02.720p.HDTV.x264-GRP" {
				return nil, errors.New("unexpected parse request")
			}
			return map[string]string{"Title": "Show Name"}, nil
		},
		Manifest: manifestWith(bundle.Indexer, caps, "127.0.0.1"),
		Settings: json.RawMessage(`{"api_key":"synthetic"}`),
		HTTP:     noRedirectClient(),
		KV:       kv,
		Cache:    NewNodeCache(0),
		Session:  sess,
		Logger:   slog.New(slog.NewTextHandler(logs, nil)),
		LogRate:  1,
	}
	plugin := loadGuest(t, host, wasm, Config{Timeout: 5 * time.Second, Env: env})
	i := newInstance(t, plugin)

	t.Run("now_ms", func(t *testing.T) {
		out, err := guestCall(t, i, `{"op":"now"}`)
		if err != nil {
			t.Fatal(err)
		}
		var ms int64
		_ = json.Unmarshal(out, &ms)
		if d := time.Since(time.UnixMilli(ms)); d < 0 || d > time.Minute {
			t.Fatalf("now_ms %d", ms)
		}
	})
	t.Run("http_do with cookies and allowed redirect", func(t *testing.T) {
		out, err := guestCall(t, i, `{"op":"http","url":"`+server.URL+`/redirect-in"}`)
		checkJSON(t, out, err, `{"body":"hi","status":200,"url":"`+server.URL+`/hello"}`)
		if _, err := guestCall(t, i, `{"op":"http","url":"`+server.URL+`/cookie"}`); err != nil || !cookieSeen {
			t.Fatalf("cookie jar: %v %v", err, cookieSeen)
		}
		if _, ok, _ := kv.Get(t.Context(), cookieKey); !ok {
			t.Fatal("cookie jar not persisted in kv")
		}
	})
	t.Run("http_do refuses hosts outside the allow-list, also on redirect", func(t *testing.T) {
		_, err := guestCall(t, i, `{"op":"http","url":"http://localhost:1/"}`)
		wantGuestError(t, err, "not in the approved allow-list")
		_, err = guestCall(t, i, `{"op":"http","url":"`+server.URL+`/redirect-out"}`)
		wantGuestError(t, err, `"other.invalid" is not in the approved allow-list`)
	})
	t.Run("http_do response cap", func(t *testing.T) {
		_, err := guestCall(t, i, `{"op":"http","url":"`+server.URL+`/large"}`)
		wantGuestError(t, err, "size limit")
	})
	t.Run("kv round trip and quota", func(t *testing.T) {
		if _, err := guestCall(t, i, `{"op":"kv_put","key":"a","value":"1"}`); err != nil {
			t.Fatal(err)
		}
		out, err := guestCall(t, i, `{"op":"kv_get","key":"a"}`)
		checkJSON(t, out, err, `{"found":true,"value":"1"}`)
		_, err = guestCall(t, i, `{"op":"kv_big","key":"b","size":2000}`)
		wantGuestError(t, err, "kv quota exceeded")
		_, err = guestCall(t, i, `{"op":"kv_put","key":"bonny:cookies","value":"x"}`)
		wantGuestError(t, err, "reserved")
		if _, err := guestCall(t, i, `{"op":"kv_delete","key":"a"}`); err != nil {
			t.Fatal(err)
		}
		out, err = guestCall(t, i, `{"op":"kv_get","key":"a"}`)
		checkJSON(t, out, err, `{"found":false,"value":""}`)
	})
	t.Run("cache, settings and session", func(t *testing.T) {
		out, err := guestCall(t, i, `{"op":"cache","key":"c","value":"v"}`)
		checkJSON(t, out, err, `{"found":true,"value":"v"}`)
		out, err = guestCall(t, i, `{"op":"settings"}`)
		checkJSON(t, out, err, `{"api_key":"synthetic"}`)
		if _, err := guestCall(t, i, `{"op":"session"}`); err != nil || string(sess.value) != `{"sid":"1"}` {
			t.Fatalf("session: %v %s", err, sess.value)
		}
	})
	t.Run("log is tagged and rate limited", func(t *testing.T) {
		for range 10 {
			if _, err := guestCall(t, i, `{"op":"log","value":"hello"}`); err != nil {
				t.Fatal(err)
			}
		}
		logs.mu.Lock()
		defer logs.mu.Unlock()
		if n := len(logs.lines); n == 0 || n > 6 {
			t.Fatalf("want 1..6 log lines under the limit, got %d", n)
		}
		if !strings.Contains(logs.lines[0], "plugin=test.host") || !strings.Contains(logs.lines[0], "msg=hello") {
			t.Fatalf("untagged log: %s", logs.lines[0])
		}
	})
	t.Run("regex, html and parse_release", func(t *testing.T) {
		out, err := guestCall(t, i, `{"op":"regex","args":{"pattern":"(?<n>\\d+)","input":"a1b22"}}`)
		if err != nil || !strings.Contains(string(out), `"value":"22"`) || !strings.Contains(string(out), `"name":"n"`) {
			t.Fatalf("regex: %s %v", out, err)
		}
		out, err = guestCall(t, i, `{"op":"replace","args":{"pattern":"(\\w+)@","input":"me@x","replacement":"$1 at "}}`)
		checkJSON(t, out, err, `"me at x"`)
		_, err = guestCall(t, i, `{"op":"regex","args":{"pattern":"\\p{IsNoSuchBlock}","input":"a"}}`)
		wantGuestError(t, err, "")
		out, err = guestCall(t, i, `{"op":"html","args":{"doc":"<ul><li class=a href=x>One</li><li>Two</li></ul>","css":"li.a"}}`)
		checkJSON(t, out, err, `[{"text":"One","html":"One","attrs":{"class":"a","href":"x"}}]`)
		_, err = guestCall(t, i, `{"op":"html","args":{"doc":"<p>","css":"[["}}`)
		wantGuestError(t, err, "invalid CSS selector")
		out, err = guestCall(t, i, `{"op":"parse","args":{"title":"Show.Name.S01E02.720p.HDTV.x264-GRP","kind":"tv"}}`)
		if err != nil || !strings.Contains(string(out), "Show Name") {
			t.Fatalf("parse_release: %s %v", out, err)
		}
	})
	t.Run("archives with limits", func(t *testing.T) {
		data, _ := json.Marshal(zipOf(t, "a.srt", "subtitle"))
		out, err := guestCall(t, i, `{"op":"archive","key":"a.srt","data":`+string(data)+`}`)
		checkJSON(t, out, err, `{"data":"subtitle","entries":[{"name":"a.srt","size":8,"dir":false}]}`)
		for _, name := range []string{"rar5.rar", "lzma2.7z"} {
			data, _ := json.Marshal(archiveFixture(t, name))
			out, err := guestCall(t, i, `{"op":"archive","key":"a.txt","data":`+string(data)+`}`)
			if err != nil || !strings.Contains(string(out), `"data":"hello"`) {
				t.Fatalf("%s: %s %v", name, out, err)
			}
		}
	})
	t.Run("large response uses result_take", func(t *testing.T) {
		out, err := guestCall(t, i, `{"op":"big","size":100000}`)
		if err != nil || len(out) != 100002 {
			t.Fatalf("big response: %d %v", len(out), err)
		}
	})
	t.Run("captcha without a service", func(t *testing.T) {
		_, err := guestCall(t, i, `{"op":"captcha"}`)
		wantGuestError(t, err, "requires capability captcha")
	})
}

func TestHostFunctionGrants(t *testing.T) {
	wasm := buildHostGuest(t)
	host := testHost(t)
	// No capabilities, a subtitle provider: every granted-only function is refused.
	env := &Env{ConfigID: "cfg-2", Manifest: manifestWith(bundle.SubtitleProvider, bundle.Capabilities{}), KV: NewMemoryKV(), HTTP: noRedirectClient(), Session: &session{}}
	i := newInstance(t, loadGuest(t, host, wasm, Config{Env: env}))
	for _, tc := range []struct{ req, want string }{
		{`{"op":"http","url":"https://example.org/"}`, "http_do requires capability http"},
		{`{"op":"kv_get","key":"a"}`, "requires capability kv"},
		{`{"op":"session"}`, "session_set requires kind indexer"},
		{`{"op":"archive","key":"a","data":"UEsFBgAAAAAAAAAAAAAAAAAAAAAAAA=="}`, "requires capability archives"},
		{`{"op":"cache","key":"a","value":"b"}`, "host service not configured"},
	} {
		_, err := guestCall(t, i, tc.req)
		wantGuestError(t, err, tc.want)
	}
	// The instance survives refused calls.
	if _, err := guestCall(t, i, `{"op":"now"}`); err != nil {
		t.Fatal(err)
	}
}

func TestPluginHTTPClientSSRF(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	t.Cleanup(server.Close)
	for _, private := range []bool{false, true} {
		m := manifestWith(bundle.SubtitleProvider, bundle.Capabilities{HTTP: &bundle.HTTP{PrivateNetworks: private}}, "127.0.0.1")
		m.Rate = &bundle.Rate{RPS: 100, Burst: 10}
		client, err := NewHTTPClient(m, HTTPOptions{})
		if err != nil {
			t.Fatal(err)
		}
		e := newHostEnv(&Env{Manifest: m, HTTP: client})
		_, err = callHTTP(t.Context(), e, []byte(`{"url":"`+server.URL+`"}`))
		if private && err != nil {
			t.Fatalf("private_networks grant refused loopback: %v", err)
		}
		if !private && (err == nil || !strings.Contains(err.Error(), "destination disallowed")) {
			t.Fatalf("loopback allowed without private_networks: %v", err)
		}
	}
}

func TestImportValidation(t *testing.T) {
	// A module importing an unknown bonny function fails at Load.
	// (module (import "bonny" "nope" (func)) (memory (export "memory") 1))
	wasm := []byte{0, 'a', 's', 'm', 1, 0, 0, 0,
		1, 4, 1, 0x60, 0, 0, // type: func () -> ()
		2, 0x0e, 1, 5, 'b', 'o', 'n', 'n', 'y', 4, 'n', 'o', 'p', 'e', 0, 0, // import
		5, 3, 1, 0, 1, // memory
		7, 0x0a, 1, 6, 'm', 'e', 'm', 'o', 'r', 'y', 2, 0, // export memory
	}
	_, err := testHost(t).Load(t.Context(), wasm, Config{})
	if err == nil || !strings.Contains(err.Error(), "unknown function bonny.nope") {
		t.Fatalf("want unknown import rejection, got %v", err)
	}
}
