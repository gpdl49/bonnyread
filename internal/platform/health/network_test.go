package health

import (
	"context"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

func TestNetworkHealthIsLocalToTheRouteAndNode(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	check := NewNetworkCheck(clock)
	proxy := &httpx.Proxy{Kind: "socks5", URL: "socks5://proxy.example"}
	build := func(host string, proxy *httpx.Proxy) httpx.ProbeTarget {
		target, ok := httpx.NewProbeTarget("https://"+host, httpx.Policy{Proxy: proxy}, "proxy")
		if !ok {
			t.Fatalf("target %q was rejected", host)
		}
		return target
	}
	targets := []httpx.ProbeTarget{
		build("indexer.example", nil), build("mirror.indexer.example", nil), build("metadata.example", nil),
		build("tracker.example", proxy), build("tracker-other.example", proxy),
	}
	onlyOne := false
	recovered := false
	dnsFailure := false
	useSameIP := false
	var called []string
	var calls sync.Mutex
	fixture := func(context.Context) []httpx.ProbeTarget {
		if onlyOne {
			return targets[:2]
		}
		return targets
	}
	probe := func(_ context.Context, target httpx.ProbeTarget) httpx.ProbeResult {
		calls.Lock()
		called = append(called, target.Host())
		calls.Unlock()
		switch target.Host() {
		case "indexer.example":
			if dnsFailure {
				return httpx.ProbeResult{Reason: httpx.ProbeDNS}
			}
			return httpx.ProbeResult{Reason: httpx.ProbeConnect, Addresses: []netip.Addr{netip.MustParseAddr("192.0.2.1")}}
		case "metadata.example":
			if dnsFailure {
				return httpx.ProbeResult{Reason: httpx.ProbeDNS}
			}
			if useSameIP {
				return httpx.ProbeResult{Reason: httpx.ProbeConnect, Addresses: []netip.Addr{netip.MustParseAddr("192.0.2.1")}}
			}
			return httpx.ProbeResult{Reason: httpx.ProbeOK, Addresses: []netip.Addr{netip.MustParseAddr("192.0.2.2")}}
		}
		if recovered {
			return httpx.ProbeResult{Reason: httpx.ProbeOK}
		}
		return httpx.ProbeResult{Reason: httpx.ProbeConnect}
	}
	onlyOne = true
	if got := check.observe(t.Context(), "direct", NetworkAction, fixture, probe); got.State != "unknown" {
		t.Fatalf("one failed domain = %+v", got)
	}
	if !slices.Equal(called, []string{"indexer.example"}) {
		t.Fatalf("probed %v", called)
	}

	now = now.Add(NetworkRefresh)
	onlyOne = false
	if got := check.observe(t.Context(), "direct", NetworkAction, fixture, probe); got.State != "healthy" {
		t.Fatalf("one failed host and one healthy host = %+v", got)
	}
	now = now.Add(NetworkRefresh)
	dnsFailure = true
	if got := check.observe(t.Context(), "direct", NetworkAction, fixture, probe); !got.Degraded() || got.Reason != "dns" {
		t.Fatalf("both independent domains failed at DNS = %+v", got)
	}
	now = now.Add(NetworkRefresh)
	dnsFailure, useSameIP = false, true
	if got := check.observe(t.Context(), "direct", NetworkAction, fixture, probe); got.State != "unknown" {
		t.Fatalf("two domains on the same IP = %+v", got)
	}

	if got := check.observe(t.Context(), "proxy", NetworkAction, fixture, probe); !got.Degraded() {
		t.Fatalf("failed proxy route = %+v", got)
	}
	if got := check.Cached("direct"); got.Degraded() {
		t.Fatalf("proxy verdict leaked to direct route: %+v", got)
	}
	recovered = true
	other := NewNetworkCheck(clock)
	if got := other.observe(t.Context(), "proxy", NetworkAction, fixture, probe); got.State != "healthy" {
		t.Fatalf("node inherited another node's outage: %+v", got)
	}
	now = now.Add(NetworkRefresh)
	if got := check.observe(t.Context(), "proxy", NetworkAction, fixture, probe); got.State != "healthy" || !got.Resumed.Equal(now) {
		t.Fatalf("recovery = %+v, want new elapsed time starting at %v", got, now)
	}
}

func TestNetworkProbeCadence(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	check := NewNetworkCheck(func() time.Time { return now })
	proxy := &httpx.Proxy{Kind: "http", URL: "http://proxy.example"}
	targets := []httpx.ProbeTarget{}
	for _, host := range []string{"tracker.example", "other-tracker.example"} {
		target, ok := httpx.NewProbeTarget("https://"+host, httpx.Policy{Proxy: proxy}, "proxy")
		if !ok {
			t.Fatal("configured target excluded")
		}
		targets = append(targets, target)
	}
	var connections atomic.Int64
	reason := httpx.ProbeOK
	probe := func(context.Context, httpx.ProbeTarget) httpx.ProbeResult {
		connections.Add(1)
		return httpx.ProbeResult{Reason: reason}
	}
	sample := func(demand ProbeDemand) NetworkStatus {
		return check.observe(t.Context(), "proxy", demand, func(context.Context) []httpx.ProbeTarget {
			return targets
		}, probe)
	}
	for range 180 {
		now = now.Add(10 * time.Second)
		_ = check.Cached("proxy")
	}
	if got := connections.Load(); got != 0 {
		t.Fatalf("healthy progress opened %d connections", got)
	}
	_ = sample(NetworkClock)
	for range 29 {
		now = now.Add(10 * time.Second)
		_ = sample(NetworkClock)
	}
	if got := connections.Load(); got != 2 {
		t.Fatalf("a healthy verdict opened %d connections within five minutes, want 2", got)
	}
	reason = httpx.ProbeConnect
	if status := sample(NetworkAction); !status.Degraded() || connections.Load() != 4 {
		t.Fatalf("destructive action reused stale health: status %+v, connections %d", status, connections.Load())
	}
	now = now.Add(19 * time.Second)
	_ = sample(NetworkClock)
	if got := connections.Load(); got != 4 {
		t.Fatalf("degraded sampling opened %d connections inside 20 seconds", got)
	}
	now = now.Add(time.Second)
	reason = httpx.ProbeOK
	if status := sample(NetworkClock); status.State != "healthy" || connections.Load() != 6 {
		t.Fatalf("degraded route failed to recheck after 20 seconds: status %+v, connections %d", status, connections.Load())
	}
}

func TestNetworkProbeRoundRunsAtMostFourHostsInParallel(t *testing.T) {
	check := NewNetworkCheck(time.Now)
	var targets []httpx.ProbeTarget
	for _, host := range []string{"a.example", "b.example", "c.example", "d.example", "e.example"} {
		target, ok := httpx.NewProbeTarget("https://"+host, httpx.Policy{}, "direct")
		if !ok {
			t.Fatal("configured target excluded")
		}
		targets = append(targets, target)
	}
	started := make(chan struct{}, len(targets))
	release := make(chan struct{})
	var count atomic.Int64
	done := make(chan struct{})
	defer func() {
		close(release)
		<-done
		if got := count.Load(); got > networkHosts {
			t.Errorf("opened %d connections in one round, want at most %d", got, networkHosts)
		}
	}()
	go func() {
		defer close(done)
		check.observe(t.Context(), "direct", NetworkAction, func(context.Context) []httpx.ProbeTarget { return targets },
			func(ctx context.Context, target httpx.ProbeTarget) httpx.ProbeResult {
				count.Add(1)
				started <- struct{}{}
				<-release
				return httpx.ProbeResult{Reason: httpx.ProbeOK}
			})
	}()
	until := time.NewTimer(5 * time.Second)
	defer until.Stop()
	for range networkHosts {
		select {
		case <-started:
		case <-until.C:
			t.Fatal("four probes did not start before any had finished")
		}
	}
	if got := count.Load(); got != networkHosts {
		t.Fatalf("opened %d connections in one round, want %d", got, networkHosts)
	}
}

func TestInitialDirectNetworkProbeWithDNSFailures(t *testing.T) {
	targets := make([]httpx.ProbeTarget, 0, 2)
	for _, host := range []string{"trackers.example", "metadata.example"} {
		target, ok := httpx.NewProbeTarget("https://"+host, httpx.Policy{}, "direct")
		if !ok {
			t.Fatal("configured target excluded")
		}
		targets = append(targets, target)
	}
	for _, test := range []struct {
		name       string
		first      httpx.ProbeReason
		second     httpx.ProbeReason
		wantOutage bool
	}{
		{"two DNS timeouts", httpx.ProbeDNS, httpx.ProbeDNS, true},
		{"two nonexistent names", httpx.ProbeDNSInconclusive, httpx.ProbeDNSInconclusive, false},
		{"DNS timeout and connection failure", httpx.ProbeDNS, httpx.ProbeConnect, true},
		{"DNS timeout and TLS failure", httpx.ProbeDNS, httpx.ProbeTLS, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			check := NewNetworkCheck(time.Now)
			got := check.observe(t.Context(), "direct", NetworkAction, func(context.Context) []httpx.ProbeTarget {
				return targets
			}, func(_ context.Context, target httpx.ProbeTarget) httpx.ProbeResult {
				if target.Host() == targets[0].Host() {
					return httpx.ProbeResult{Reason: test.first}
				}
				result := httpx.ProbeResult{Reason: test.second}
				if test.second == httpx.ProbeConnect || test.second == httpx.ProbeTLS {
					result.Addresses = []netip.Addr{netip.MustParseAddr("192.0.2.10")}
				}
				return result
			})
			if got.Degraded() != test.wantOutage || (test.wantOutage && got.Reason != "dns") {
				t.Fatalf("first round %+v, want degraded %t", got, test.wantOutage)
			}
		})
	}
}

func TestMissingProxyNameDegradesRoute(t *testing.T) {
	check := NewNetworkCheck(time.Now)
	proxy := &httpx.Proxy{Kind: "http", URL: "http://missing-proxy.invalid:8080"}
	var targets []httpx.ProbeTarget
	for _, hostname := range []string{"tracker.example", "indexer.example"} {
		target, ok := httpx.NewProbeTarget("https://"+hostname, httpx.Policy{Proxy: proxy}, "fixture-proxy")
		if !ok {
			t.Fatalf("configured host %q excluded", hostname)
		}
		targets = append(targets, target)
	}
	var attempts atomic.Int64
	status := check.observe(t.Context(), "fixture-proxy", NetworkAction, func(context.Context) []httpx.ProbeTarget {
		return targets
	}, func(context.Context, httpx.ProbeTarget) httpx.ProbeResult {
		attempts.Add(1)
		return httpx.ProbeResult{Reason: httpx.ProbeDNS}
	})
	if !status.Degraded() || status.Reason != "dns" || attempts.Load() != 2 {
		t.Fatalf("missing proxy health = %+v after %d attempts, want degraded DNS after two", status, attempts.Load())
	}
}
