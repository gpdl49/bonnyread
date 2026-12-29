package manager

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/plugins"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/plugintest"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/registry"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/trust"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

var guestWASM struct {
	once sync.Once
	wasm []byte
	err  error
}

func hostGuest(t *testing.T) []byte {
	t.Helper()
	guestWASM.once.Do(func() {
		dir, err := os.MkdirTemp("", "hostguest")
		if err != nil {
			guestWASM.err = err
			return
		}
		defer os.RemoveAll(dir)
		path := filepath.Join(dir, "g.wasm")
		cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-buildmode=c-shared", "-o", path, ".")
		cmd.Dir = filepath.Join("..", "testdata", "hostguest")
		cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=-mod=mod")
		if out, err := cmd.CombinedOutput(); err != nil {
			guestWASM.err = errors.New(err.Error() + "\n" + string(out))
			return
		}
		guestWASM.wasm, guestWASM.err = os.ReadFile(path)
	})
	if guestWASM.err != nil {
		t.Fatal(guestWASM.err)
	}
	return guestWASM.wasm
}

// cacheDir is shared by every test's Host so each module compiles once per
// test binary (the cache is keyed by module hash, PLT-139).
var cacheDir string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "plugin-cache")
	if err != nil {
		panic(err)
	}
	cacheDir = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

type fixture struct {
	store    *store.Store
	registry *registry.Registry
	manager  *Manager
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	s, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	host, err := plugins.NewHost(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	r := &registry.Registry{Store: s, Policy: trust.AllowAny}
	m := &Manager{Host: host, Registry: r, Services: Services{Cache: plugins.NewNodeCache(0)}}
	t.Cleanup(func() {
		m.Close()
		_ = host.Close(context.Background())
	})
	return &fixture{store: s, registry: r, manager: m}
}

func (f *fixture) install(t *testing.T, version string, approve bool) string {
	t.Helper()
	manifest := plugintest.Manifest("example.guest", version, map[string]string{"capabilities": `{"kv":{"quota_kb":4}}`})
	data := plugintest.Package(t, manifest, hostGuest(t), nil)
	res, err := f.registry.Install(t.Context(), registry.InstallRequest{Name: "g.bnyplug", Data: data, AllowUnsigned: true})
	if err != nil {
		t.Fatal(err)
	}
	if approve {
		if _, err := f.registry.Approve(t.Context(), res.Plugin.ID, "admin", nil); err != nil {
			t.Fatal(err)
		}
	}
	return res.Plugin.ID
}

var cfg = ConfigRef{OwnerType: "subtitle_provider", OwnerID: "7", Settings: json.RawMessage(`{"api_key":"synthetic"}`), Concurrency: 1}

func call(t *testing.T, m *Manager, op string) (json.RawMessage, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second) // first calls compile; slow under -race
	defer cancel()
	return m.Call(ctx, "example.guest", cfg, "bonny_host", json.RawMessage(op))
}

func TestCallPoolAndKV(t *testing.T) {
	f := newFixture(t)
	if _, err := call(t, f.manager, `{"op":"now"}`); !errors.Is(err, ErrNotEnabled) {
		t.Fatalf("call before install: %v", err)
	}
	f.install(t, "1.0.0", true)
	// Credentials arrive at configure (PLT-148).
	out, err := call(t, f.manager, `{"op":"sleep","size":0}`)
	if err != nil || string(out) != `{"api_key":"synthetic"}` {
		t.Fatalf("configure: %s %v", out, err)
	}
	// Concurrency 1 reuses the one instance.
	for want := 1; want <= 3; want++ {
		out, err := call(t, f.manager, `{"op":"count"}`)
		if err != nil || string(out) != string(rune('0'+want)) {
			t.Fatalf("count %d: %s %v", want, out, err)
		}
	}
	if _, err := call(t, f.manager, `{"op":"kv_put","key":"a","value":"b"}`); err != nil {
		t.Fatal(err)
	}
	kv := &registry.KV{Store: f.store, OwnerType: cfg.OwnerType, OwnerID: cfg.OwnerID}
	if v, ok, err := kv.Get(t.Context(), "a"); err != nil || !ok || string(v) != "b" {
		t.Fatalf("kv in database: %q %v %v", v, ok, err)
	}
	// New settings replace the pool and reconfigure.
	other := cfg
	other.Settings = json.RawMessage(`{"api_key":"rotated"}`)
	out, err = f.manager.Call(t.Context(), "example.guest", other, "bonny_host", json.RawMessage(`{"op":"sleep","size":0}`))
	if err != nil || string(out) != `{"api_key":"rotated"}` {
		t.Fatalf("settings change: %s %v", out, err)
	}
}

func TestPolicyCeilingAtRuntime(t *testing.T) {
	f := newFixture(t)
	f.install(t, "1.0.0", true) // unverified, accepted under any
	f.registry.Policy = trust.AllowSigned
	if _, err := call(t, f.manager, `{"op":"now"}`); !errors.Is(err, ErrNotEnabled) {
		t.Fatalf("unverified plug-in ran under signed: %v", err)
	}
	f.registry.Policy = trust.AllowNone
	if _, err := call(t, f.manager, `{"op":"now"}`); !errors.Is(err, ErrNotEnabled) {
		t.Fatalf("third-party plug-in ran under none: %v", err)
	}
	f.registry.Policy = trust.AllowAny
	if _, err := call(t, f.manager, `{"op":"now"}`); err != nil {
		t.Fatal(err)
	}
}

func TestAutoDisableAfterFiveTraps(t *testing.T) {
	f := newFixture(t)
	id := f.install(t, "1.0.0", true)
	var failures int
	f.manager.OnFailure = func(string, ConfigRef, error) { failures++ }
	for i := range 5 {
		_, err := call(t, f.manager, `{"op":"trap"}`)
		var execution *plugins.ExecutionError
		if !errors.As(err, &execution) {
			t.Fatalf("trap %d: %v", i, err)
		}
		// A guest error is not a trap and keeps the instance.
		if i == 0 {
			if _, err := call(t, f.manager, `{"op":"nope"}`); err == nil || isExecution(err) {
				t.Fatalf("guest error: %v", err)
			}
		}
	}
	if failures != 5 {
		t.Fatalf("backoff hook saw %d failures", failures)
	}
	got, err := f.registry.Get(t.Context(), id)
	if err != nil || got.Enabled || got.DisabledReason != registry.DisabledAuto {
		t.Fatalf("after five traps: %+v %v", got, err)
	}
	if _, err := call(t, f.manager, `{"op":"now"}`); !errors.Is(err, ErrNotEnabled) {
		t.Fatalf("call after auto-disable: %v", err)
	}
	disabled, err := f.registry.AutoDisabled(t.Context())
	if err != nil || len(disabled) != 1 {
		t.Fatalf("auto-disabled list: %v %v", disabled, err)
	}
}

func TestUpgradeDrainsOldVersion(t *testing.T) {
	f := newFixture(t)
	first := f.install(t, "1.0.0", true)
	if _, err := call(t, f.manager, `{"op":"count"}`); err != nil {
		t.Fatal(err)
	}
	slow := make(chan error, 1)
	go func() {
		_, err := call(t, f.manager, `{"op":"sleep","size":400}`)
		slow <- err
	}()
	time.Sleep(100 * time.Millisecond)
	second := f.install(t, "1.1.0", true) // unverified installs are always held, so approve
	if err := f.manager.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-slow; err != nil {
		t.Fatalf("in-flight call on the old version: %v", err)
	}
	out, err := call(t, f.manager, `{"op":"count"}`)
	if err != nil || string(out) != "1" {
		t.Fatalf("new version should start fresh: %s %v", out, err)
	}
	if loaded, _ := f.manager.Loaded("example.guest"); loaded != second || loaded == first {
		t.Fatalf("loaded %s, want %s", loaded, second)
	}
	// Disable closes the pools.
	if _, err := f.registry.SetEnabled(t.Context(), second, false, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.Reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.manager.Loaded("example.guest"); ok {
		t.Fatal("disabled plug-in still loaded")
	}
}

func TestWatchFollowsOtherNodes(t *testing.T) {
	f := newFixture(t)
	f.install(t, "1.0.0", true)
	if _, err := call(t, f.manager, `{"op":"count"}`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// The node's change-log tailer wakes the watcher (PLT-069, PLT-152).
	tailer := &store.ChangeTailer{Store: f.store, Interval: 20 * time.Millisecond, OnChanges: func(rows []store.ChangeRow) {
		for _, row := range rows {
			if row.Topic == registry.EventTopic && row.Type == registry.EventChanged {
				f.manager.Notify()
			}
		}
	}}
	go func() { _ = tailer.Run(ctx) }()
	go func() { _ = f.manager.Watch(ctx, time.Hour) }()
	time.Sleep(50 * time.Millisecond)
	// Another node's registry upgrades the plug-in.
	other := &registry.Registry{Store: f.store, Policy: trust.AllowAny}
	data := plugintest.Package(t, plugintest.Manifest("example.guest", "1.2.0", map[string]string{"capabilities": `{"kv":{"quota_kb":4}}`}), hostGuest(t), nil)
	res, err := other.Install(t.Context(), registry.InstallRequest{Name: "g.bnyplug", Data: data, AllowUnsigned: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Approve(t.Context(), res.Plugin.ID, "admin", nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := f.manager.Loaded("example.guest"); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("watcher did not retire the old version")
		}
		time.Sleep(20 * time.Millisecond)
	}
	out, err := call(t, f.manager, `{"op":"count"}`)
	if err != nil || string(out) != "1" || !strings.Contains(mustLoaded(t, f.manager), res.Plugin.ID) {
		t.Fatalf("after watch: %s %v", out, err)
	}
}

func mustLoaded(t *testing.T, m *Manager) string {
	t.Helper()
	id, _ := m.Loaded("example.guest")
	return id
}

func TestHealthChecks(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	if issues, err := (CacheCheck{StateDir: dir}).Run(t.Context()); err != nil || len(issues) != 0 {
		t.Fatalf("writable cache: %v %v", issues, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blocked"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if issues, _ := (CacheCheck{StateDir: filepath.Join(dir, "blocked")}).Run(t.Context()); len(issues) != 1 || issues[0].Code != CodePluginCache {
		t.Fatalf("unwritable cache: %v", issues)
	}
	id := f.install(t, "1.0.0", true)
	check := DisabledCheck{Registry: f.registry}
	if issues, err := check.Run(t.Context()); err != nil || len(issues) != 0 {
		t.Fatalf("healthy: %v %v", issues, err)
	}
	if _, err := f.registry.SetEnabled(t.Context(), id, false, registry.DisabledAuto); err != nil {
		t.Fatal(err)
	}
	if issues, _ := check.Run(t.Context()); len(issues) != 1 || issues[0].Subject != id || issues[0].Code != CodePluginDisabled {
		t.Fatalf("auto-disabled: %v", issues)
	}
	if _, err := f.registry.SetEnabled(t.Context(), id, true, ""); err != nil {
		t.Fatal(err)
	}
	if issues, _ := check.Run(t.Context()); len(issues) != 0 {
		t.Fatalf("re-enabled: %v", issues)
	}
}

// Failures on different nodes add up to the auto-disable limit (PLT-151).
func TestAutoDisableCountsAcrossNodes(t *testing.T) {
	f := newFixture(t)
	id := f.install(t, "1.0.0", true)
	other := &Manager{Host: f.manager.Host, Registry: f.registry, Services: Services{Cache: plugins.NewNodeCache(0)}}
	t.Cleanup(other.Close)
	for i, m := range []*Manager{f.manager, other, f.manager, other, f.manager} {
		if _, err := call(t, m, `{"op":"trap"}`); !isExecution(err) {
			t.Fatalf("trap %d: %v", i, err)
		}
		got, err := f.registry.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if want := i < 4; got.Enabled != want {
			t.Fatalf("after %d traps on two nodes: enabled %v", i+1, got.Enabled)
		}
	}
}
