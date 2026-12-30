package health

import (
	"context"
	"net/netip"
	"slices"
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
	fixture := func(context.Context) []httpx.ProbeTarget {
		if onlyOne {
			return targets[:2]
		}
		return targets
	}
	probe := func(_ context.Context, target httpx.ProbeTarget) httpx.ProbeResult {
		called = append(called, target.Host())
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
	if got := check.observe(t.Context(), "direct", fixture, probe); got.State != "unknown" {
		t.Fatalf("one failed domain = %+v", got)
	}
	if !slices.Equal(called, []string{"indexer.example"}) {
		t.Fatalf("probed %v", called)
	}

	now = now.Add(networkCache)
	onlyOne = false
	if got := check.observe(t.Context(), "direct", fixture, probe); got.State != "healthy" {
		t.Fatalf("one failed host and one healthy host = %+v", got)
	}
	now = now.Add(networkCache)
	dnsFailure = true
	if got := check.observe(t.Context(), "direct", fixture, probe); !got.Degraded() || got.Reason != "dns" {
		t.Fatalf("both previously independent domains failed at DNS = %+v", got)
	}
	now = now.Add(networkCache)
	dnsFailure, useSameIP = false, true
	if got := check.observe(t.Context(), "direct", fixture, probe); got.State != "unknown" {
		t.Fatalf("two domains on the same IP = %+v", got)
	}

	if got := check.observe(t.Context(), "proxy", fixture, probe); !got.Degraded() {
		t.Fatalf("failed proxy route = %+v", got)
	}
	if got := check.Cached("direct"); got.Degraded() {
		t.Fatalf("proxy verdict leaked to direct route: %+v", got)
	}
	recovered = true
	other := NewNetworkCheck(clock)
	if got := other.observe(t.Context(), "proxy", fixture, probe); got.State != "healthy" {
		t.Fatalf("node inherited another node's outage: %+v", got)
	}
	now = now.Add(networkCache)
	if got := check.observe(t.Context(), "proxy", fixture, probe); got.State != "healthy" || !got.Resumed.Equal(now) {
		t.Fatalf("recovery = %+v, want new elapsed time starting at %v", got, now)
	}
}
