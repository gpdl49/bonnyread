package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func buildGuest(t *testing.T, flags ...string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "guest.wasm")
	args := append([]string{"build", "-buildmode=c-shared", "-o", path}, flags...)
	cmd := exec.CommandContext(t.Context(), filepath.Join(runtime.GOROOT(), "bin", "go"),
		append(args, "./testdata/guest")...)
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build WASI reactor: %v\n%s", err, output)
	}
	wasm, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return wasm
}

func TestHost(t *testing.T) {
	wasm := buildGuest(t)
	stateDir := t.TempDir()
	host, err := NewHost(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := host.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if _, err := os.Stat(filepath.Join(stateDir, "wasm-cache")); err != nil {
		t.Fatal(err)
	}

	plugin := loadGuest(t, host, wasm, Config{Timeout: time.Second})
	t.Run("ABI round trip", func(t *testing.T) {
		i := newInstance(t, plugin)
		result, err := i.Describe(t.Context())
		checkJSON(t, result, err, `{"abi":1,"initialized":1}`)
		result, err = i.Configure(t.Context(), json.RawMessage(`{"synthetic":true}`))
		checkJSON(t, result, err, `{"ok":true}`)
		first, err := i.Call(t.Context(), "bonny_search", json.RawMessage(`{"term":"one"}`))
		checkJSON(t, first, err, `{"term":"one"}`)
		result, err = i.Call(t.Context(), "bonny_search", json.RawMessage(`{"term":"two"}`))
		checkJSON(t, result, err, `{"term":"two"}`)
		checkJSON(t, first, nil, `{"term":"one"}`)
		result, err = i.Call(t.Context(), "bonny_test", json.RawMessage(`{}`))
		checkJSON(t, result, err, `{"synthetic":true}`)
		result, err = i.Describe(t.Context())
		checkJSON(t, result, err, `{"abi":1,"initialized":1}`)
	})
	t.Run("input and operation validation", func(t *testing.T) {
		i := newInstance(t, plugin)
		excess := make(json.RawMessage, DefaultMemoryPages*wasmPageBytes+1)
		_, err := i.Call(t.Context(), "bonny_search", excess)
		if !errors.Is(err, ErrInputTooLong) {
			t.Fatalf("oversized input: %v", err)
		}
		if _, err := i.Call(t.Context(), "bonny_search", json.RawMessage("bad JSON")); err == nil {
			t.Fatal("accepted malformed input")
		}
		for _, export := range []string{"_initialize", "bonny_missing", "bonny_free", "bonny_wrong_signature"} {
			if _, err := i.Call(t.Context(), export, json.RawMessage(`{}`)); !errors.Is(err, ErrNoOperation) {
				t.Fatalf("%s: %v", export, err)
			}
		}
		result, err := i.Call(t.Context(), "bonny_search", json.RawMessage(`{}`))
		checkJSON(t, result, err, `{}`)
	})
	t.Run("reported error preserves instance", func(t *testing.T) {
		i := newInstance(t, plugin)
		_, err := i.Call(t.Context(), "bonny_reject", json.RawMessage(`{}`))
		var guestErr *GuestError
		if !errors.As(err, &guestErr) || guestErr.Message != "synthetic rejection" {
			t.Fatalf("expected guest error, got %v", err)
		}
		result, err := i.Call(t.Context(), "bonny_search", json.RawMessage(`{}`))
		checkJSON(t, result, err, `{}`)
	})
	t.Run("least privilege WASI", func(t *testing.T) {
		t.Setenv("BONNY_TEST_ENV", "synthetic")
		path := filepath.Join(t.TempDir(), "synthetic.txt")
		if err := os.WriteFile(path, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
		i := newInstance(t, plugin)
		input, err := json.Marshal(path)
		if err != nil {
			t.Fatal(err)
		}
		result, err := i.Call(t.Context(), "bonny_wasi", input)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Args, Env                int
			FileDenied, SocketDenied bool
			Unix                     int64
			Monotonic, Random        bool
		}
		if err := json.Unmarshal(result, &got); err != nil {
			t.Fatal(err)
		}
		if got.Args != 0 || got.Env != 0 || !got.FileDenied || !got.SocketDenied ||
			got.Unix < time.Now().Add(-time.Minute).Unix() || !got.Monotonic || !got.Random {
			t.Fatalf("unexpected WASI access: %s", result)
		}
	})
	t.Run("trap discards only the affected reactor", func(t *testing.T) {
		i := newInstance(t, plugin)
		sibling := newInstance(t, plugin)
		_, err := i.Call(t.Context(), "bonny_trap", json.RawMessage(`{}`))
		var execution *ExecutionError
		if !errors.As(err, &execution) || execution.Export != "bonny_trap" || execution.Stderr != strings.Repeat("x", stderrCap) {
			t.Fatalf("expected trap with bounded stderr, got %v", err)
		}
		assertClosed(t, i)
		result, err := sibling.Call(t.Context(), "bonny_search", json.RawMessage(`{}`))
		checkJSON(t, result, err, `{}`)
	})

	for _, export := range []string{"bonny_bad_result", "bonny_not_json", "bonny_grow"} {
		t.Run(export+" discards reactor", func(t *testing.T) {
			i := newInstance(t, plugin)
			_, err := i.Call(t.Context(), export, json.RawMessage(`{}`))
			var execution *ExecutionError
			if !errors.As(err, &execution) {
				t.Fatalf("expected failure, got %v", err)
			}
			assertClosed(t, i)
		})
	}
	t.Run("memory cap independent with shared cache", func(t *testing.T) {
		larger := loadGuest(t, host, wasm, Config{MemoryLimitPages: 1024})
		i := newInstance(t, larger)
		result, err := i.Call(t.Context(), "bonny_grow", json.RawMessage(`{}`))
		checkJSON(t, result, err, `true`)
		small := newInstance(t, plugin)
		if _, err := small.Call(t.Context(), "bonny_grow", json.RawMessage(`{}`)); err == nil {
			t.Fatal("small runtime inherited the larger runtime's memory limit")
		}
		assertClosed(t, small)
	})
	t.Run("cleanup trap discards reactor", func(t *testing.T) {
		i := newInstance(t, plugin)
		_, err := i.Call(t.Context(), "bonny_search", json.RawMessage(`"trap-on-free"`))
		var execution *ExecutionError
		if !errors.As(err, &execution) || execution.Export != "bonny_free" {
			t.Fatalf("expected cleanup trap, got %v", err)
		}
		assertClosed(t, i)
	})
	t.Run("host timeout", func(t *testing.T) {
		short := loadGuest(t, host, wasm, Config{Timeout: 250 * time.Millisecond})
		i := newInstance(t, short)
		_, err := i.Call(t.Context(), "bonny_spin", json.RawMessage(`{}`))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected deadline, got %v", err)
		}
		assertClosed(t, i)
	})
	t.Run("caller deadline", func(t *testing.T) {
		i := newInstance(t, plugin)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		_, err := i.Call(ctx, "bonny_spin", json.RawMessage(`{}`))
		if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() == nil {
			t.Fatalf("expected caller deadline, got %v", err)
		}
		assertClosed(t, i)
	})
	t.Run("initialization timeout", func(t *testing.T) {
		stuck := loadGuest(t, host, buildGuest(t, "-ldflags=-X main.version=spin-init"), Config{Timeout: 250 * time.Millisecond})
		i, err := stuck.NewInstance(t.Context())
		var execution *ExecutionError
		if i != nil || !errors.Is(err, context.DeadlineExceeded) ||
			!errors.As(err, &execution) || execution.Export != "_initialize" {
			t.Fatalf("expected initialization timeout, got %v", err)
		}
	})
	t.Run("ABI mismatch", func(t *testing.T) {
		other := loadGuest(t, host, buildGuest(t, "-ldflags=-X main.version=2"), Config{})
		if _, err := other.NewInstance(t.Context()); err == nil || !strings.Contains(err.Error(), "unsupported plug-in ABI 2") {
			t.Fatalf("expected version rejection, got %v", err)
		}
	})
}

func loadGuest(t *testing.T, host *Host, wasm []byte, cfg Config) *Plugin {
	t.Helper()
	plugin, err := host.Load(t.Context(), wasm, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := plugin.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return plugin
}

func newInstance(t *testing.T, plugin *Plugin) *Instance {
	t.Helper()
	i, err := plugin.NewInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := i.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return i
}

func checkJSON(t *testing.T, got json.RawMessage, err error, want string) {
	t.Helper()
	if err != nil || string(got) != want {
		t.Fatalf("got %s, error %v; want %s", got, err, want)
	}
}

func assertClosed(t *testing.T, i *Instance) {
	t.Helper()
	if _, err := i.Describe(t.Context()); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected discarded instance, got %v", err)
	}
}

type passKey struct{}

func (passKey) PluginCallKey() {}

type hiddenKey struct{}

func TestGuestContextPassesOnlyCallKeys(t *testing.T) {
	ctx := context.WithValue(context.WithValue(t.Context(), passKey{}, "lane"), hiddenKey{}, "secret")
	g := guestContext{ctx}
	if g.Value(passKey{}) != "lane" || g.Value(hiddenKey{}) != nil {
		t.Fatalf("pass %v hidden %v", g.Value(passKey{}), g.Value(hiddenKey{}))
	}
}
