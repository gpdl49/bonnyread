// Package conformance replays a first-party plug-in's conformance kit
// (PLT-153). A kit is a plug-in module directory with manifest.json and
// conformance/kit.json. The harness builds the module for wasip1, loads it in
// the real host with the manifest's grants, answers http_do from recorded
// exchanges and compares every output with the expected one.
package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/plugins"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
)

// Kit is conformance/kit.json.
type Kit struct {
	Settings json.RawMessage `json:"settings"`
	Cases    []Case          `json:"cases"`
}

// Case is one guest call. Exactly one of Expect and ExpectError is set.
type Case struct {
	Name        string          `json:"name"`
	Export      string          `json:"export"`
	Input       json.RawMessage `json:"input"`
	HTTP        []Exchange      `json:"http"`
	Expect      json.RawMessage `json:"expect,omitempty"`
	ExpectError string          `json:"expect_error,omitempty"`
}

// Exchange is one recorded HTTP request and its response.
type Exchange struct {
	Request struct {
		Method  string            `json:"method"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers,omitempty"`
	} `json:"request"`
	Response struct {
		Status   int                 `json:"status"`
		Headers  map[string][]string `json:"headers,omitempty"`
		Body     string              `json:"body,omitempty"`
		BodyFile string              `json:"body_file,omitempty"`
	} `json:"response"`
}

// Build compiles the plug-in module in dir to WASM.
func Build(dir string) ([]byte, error) {
	out, err := os.MkdirTemp("", "conformance")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(out)
	path := filepath.Join(out, "plugin.wasm")
	cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-buildmode=c-shared", "-trimpath", "-o", path, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=-mod=mod")
	if output, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("build %s: %w\n%s", dir, err, output)
	}
	return os.ReadFile(path)
}

// Run builds the plug-in in dir and replays its kit as subtests. Cases run in
// order on one instance and share one kv store, so a case may depend on state
// an earlier case left.
func Run(t *testing.T, dir string) {
	t.Helper()
	manifestData, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := bundle.ParseManifest(manifestData)
	if err != nil {
		t.Fatalf("manifest.json: %v", err)
	}
	kitData, err := os.ReadFile(filepath.Join(dir, "conformance", "kit.json"))
	if err != nil {
		t.Fatal(err)
	}
	var kit Kit
	decoder := json.NewDecoder(bytes.NewReader(kitData))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&kit); err != nil {
		t.Fatalf("kit.json: %v", err)
	}
	if len(kit.Cases) == 0 {
		t.Fatal("kit.json has no cases")
	}
	wasm, err := Build(dir)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	host, err := plugins.NewHost(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close(context.Background())
	replay := &replayer{fixtures: filepath.Join(dir, "conformance")}
	env := &plugins.Env{
		ConfigID: "conformance", Manifest: manifest, Settings: kit.Settings,
		HTTP: replay, KV: plugins.NewMemoryKV(), Cache: plugins.NewNodeCache(1 << 20),
	}
	plugin, err := host.Load(ctx, wasm, plugins.Config{Env: env})
	if err != nil {
		t.Fatal(err)
	}
	defer plugin.Close(context.Background())
	instance, err := plugin.NewInstance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close(context.Background())

	described, err := instance.Describe(ctx)
	if err != nil {
		t.Fatalf("describe: %v", err)
	}
	if _, err := bundle.ParseManifest(described); err != nil {
		t.Fatalf("describe returned an invalid manifest: %v", err)
	}
	if !jsonEqual(described, manifestData) {
		t.Fatalf("describe returned %s, want manifest.json", described)
	}
	if _, err := instance.Configure(ctx, kit.Settings); err != nil {
		t.Fatalf("configure: %v", err)
	}

	for _, c := range kit.Cases {
		ok := t.Run(c.Name, func(t *testing.T) {
			if (c.Expect == nil) == (c.ExpectError == "") {
				t.Fatal("set exactly one of expect and expect_error")
			}
			replay.start(t, c.HTTP)
			output, err := instance.Call(ctx, c.Export, c.Input)
			replay.finish(t)
			if c.ExpectError != "" {
				var guestErr *plugins.GuestError
				if !errors.As(err, &guestErr) {
					t.Fatalf("error = %v, want guest error %q", err, c.ExpectError)
				}
				if !strings.Contains(guestErr.Message, c.ExpectError) {
					t.Fatalf("guest error = %q, want %q", guestErr.Message, c.ExpectError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !jsonEqual(output, c.Expect) {
				t.Fatalf("output = %s\nwant %s", output, c.Expect)
			}
		})
		if !ok {
			// Later cases may rely on state from this one.
			return
		}
	}
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// replayer answers http_do from the current case's exchanges in order.
type replayer struct {
	fixtures string
	mu       sync.Mutex
	t        *testing.T
	pending  []Exchange
	failures []string
}

func (r *replayer) start(t *testing.T, exchanges []Exchange) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.t, r.pending, r.failures = t, append([]Exchange(nil), exchanges...), nil
}

func (r *replayer) finish(t *testing.T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.failures {
		t.Error(f)
	}
	for _, e := range r.pending {
		t.Errorf("request not sent: %s %s", method(e), e.Request.URL)
	}
	r.t, r.pending = nil, nil
}

func method(e Exchange) string {
	if e.Request.Method == "" {
		return http.MethodGet
	}
	return e.Request.Method
}

func (r *replayer) Do(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fail := func(format string, args ...any) (*http.Response, error) {
		msg := fmt.Sprintf(format, args...)
		r.failures = append(r.failures, msg)
		return nil, errors.New(msg)
	}
	if len(r.pending) == 0 {
		return fail("unexpected request: %s %s", req.Method, req.URL)
	}
	e := r.pending[0]
	r.pending = r.pending[1:]
	if req.Method != method(e) || req.URL.String() != e.Request.URL {
		return fail("request = %s %s, want %s %s", req.Method, req.URL, method(e), e.Request.URL)
	}
	for name, want := range e.Request.Headers {
		if got := req.Header.Get(name); got != want {
			return fail("request header %s = %q, want %q", name, got, want)
		}
	}
	body := []byte(e.Response.Body)
	if e.Response.BodyFile != "" {
		path := filepath.Join(r.fixtures, filepath.FromSlash(e.Response.BodyFile))
		if !strings.HasPrefix(path, r.fixtures+string(filepath.Separator)) {
			return fail("body_file %q is outside the kit", e.Response.BodyFile)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fail("body_file: %v", err)
		}
		body = data
	}
	header := http.Header{}
	for k, v := range e.Response.Headers {
		header[http.CanonicalHeaderKey(k)] = v
	}
	status := e.Response.Status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{
		StatusCode: status, Status: http.StatusText(status), Header: header,
		Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: req,
	}, nil
}
