package manager

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/plugins/approval"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/plugintest"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/registry"
	"github.com/gpdl49/bonnyread/internal/platform/ratelimit"
)

func TestRateKeyFromManifest(t *testing.T) {
	m, err := bundle.ParseManifest(plugintest.Manifest("example.rate", "1.0.0", map[string]string{
		"rate": `{"rps":4,"burst":8}`,
		"quotas": `[{"name":"per_second","per":"second","limit":2},{"name":"searches","per":"day","limit_from_setting":"search_cap"},` +
			`{"name":"downloads","per":"day","limit":10,"reset":{"at":"03:30","tz":"Europe/Berlin"}},{"name":"weekly","per":"week","limit":70},{"name":"monthly","per":"month","limit":100}]`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RateKey("k", m, nil); err == nil {
		t.Fatal("a limit_from_setting quota without an approved value was accepted")
	}
	key, err := RateKey("k", m, approval.QuotaSettings{"search_cap": 50})
	if err != nil {
		t.Fatal(err)
	}
	if key.Scope != ratelimit.Global || key.Interval != 500*time.Millisecond {
		t.Fatalf("scope %s interval %s", key.Scope, key.Interval)
	}
	if len(key.Quotas) != 4 || key.Quotas[0].Limit != 50 || key.Quotas[0].Window != ratelimit.Day ||
		key.Quotas[1].Reset == nil || key.Quotas[1].Reset.At != 3*time.Hour+30*time.Minute ||
		key.Quotas[2].Window != ratelimit.Week || key.Quotas[3].Window != ratelimit.Month {
		t.Fatalf("quotas %+v", key.Quotas)
	}
	if len(key.Lanes) != 2 || key.Lanes[0].Name != LaneInteractive || key.Lanes[0].Reserve == 0 {
		t.Fatalf("lanes %+v", key.Lanes)
	}
}

// TestHTTPUsesSharedRateKey runs http_do against the real limiter: the
// manifest's daily quota is enforced per configuration, and a 429 with
// Retry-After cools the key down for every later call (PLT-131, PLT-147).
func TestHTTPUsesSharedRateKey(t *testing.T) {
	f := newFixture(t)
	f.manager.RateLimiter = ratelimit.New(f.store.State.DB)
	var limited atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if limited.Load() {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	manifest := plugintest.Manifest("example.guest", "1.0.0", map[string]string{
		"hosts":        `["127.0.0.1"]`,
		"capabilities": `{"http":{"private_networks":true}}`,
		"rate":         `{"rps":1000,"burst":1}`,
		"quotas":       `[{"name":"requests","per":"day","limit":2}]`,
	})
	res, err := f.registry.Install(t.Context(), registry.InstallRequest{Name: "g.bnyplug", Data: plugintest.Package(t, manifest, hostGuest(t), nil), AllowUnsigned: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.registry.Approve(t.Context(), res.Plugin.ID, "admin", nil); err != nil {
		t.Fatal(err)
	}
	request, _ := json.Marshal(map[string]string{"op": "http", "url": upstream.URL})
	interactive := WithLane(t.Context(), LaneInteractive)
	ok := func(out json.RawMessage, err error) bool {
		return err == nil && strings.Contains(string(out), `"status":200`)
	}
	// Background work may not take the interactive reserve (one of two).
	if out, err := call(t, f.manager, string(request)); !ok(out, err) {
		t.Fatalf("background request: %s %v", out, err)
	}
	if _, err := call(t, f.manager, string(request)); err == nil || !strings.Contains(err.Error(), `lane "background" has no "requests" budget`) {
		t.Fatalf("background request into the interactive reserve: %v", err)
	}
	if out, err := f.manager.Call(interactive, "example.guest", cfg, "bonny_host", request); !ok(out, err) {
		t.Fatalf("interactive request: %s %v", out, err)
	}
	if _, err := f.manager.Call(interactive, "example.guest", cfg, "bonny_host", request); err == nil || !strings.Contains(err.Error(), `no "requests" budget`) {
		t.Fatalf("request beyond the daily quota of 2: %v", err)
	}

	// Another configuration has its own key; a 429 cools it down.
	other := cfg
	other.OwnerID = "8"
	limited.Store(true)
	out, err := f.manager.Call(t.Context(), "example.guest", other, "bonny_host", request)
	if err != nil || !strings.Contains(string(out), `"status":429`) {
		t.Fatalf("limited response: %s %v", out, err)
	}
	_, err = f.manager.Call(t.Context(), "example.guest", other, "bonny_host", request)
	if err == nil || !strings.Contains(err.Error(), "cooling down") {
		t.Fatalf("call during cooldown: %v", err)
	}
	var cooldown *ratelimit.ErrCooldown
	if _, err := f.manager.RateLimiter.Acquire(t.Context(), RateKeyName(other), LaneInteractive); !errors.As(err, &cooldown) {
		t.Fatalf("rate key not cooling down: %v", err)
	}
}
