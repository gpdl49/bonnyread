package health

import (
	"context"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"golang.org/x/net/publicsuffix"
)

const (
	networkCache = 20 * time.Second
	networkHosts = 4
)

type NetworkStatus struct {
	State  string
	Reason string
	// Resumed is the earliest point from which elapsed time can safely be
	// credited after this node restarted or detected a recovery.
	Resumed time.Time
}

func (s NetworkStatus) Degraded() bool { return s.State == "degraded" }

type routeStatus struct {
	NetworkStatus
	checked   time.Time
	addresses map[string][]netip.Addr
	mu        sync.Mutex
}

// NetworkCheck holds observations local to the worker node. Its scheduled
// health check only publishes cached results. Download work drives probes.
type NetworkCheck struct {
	Now                func() time.Time
	ClientDisconnected func() bool

	mu      sync.Mutex
	started time.Time
	routes  map[string]*routeStatus
}

func NewNetworkCheck(now func() time.Time) *NetworkCheck {
	return &NetworkCheck{Now: now, started: now(), routes: make(map[string]*routeStatus)}
}

func (*NetworkCheck) ID() string              { return "network" }
func (*NetworkCheck) Scope() Scope            { return ScopeNode }
func (*NetworkCheck) Interval() time.Duration { return networkCache }
func (*NetworkCheck) Triggers() []string      { return nil }

func (c *NetworkCheck) route(id string) (*routeStatus, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.routes == nil {
		c.routes = make(map[string]*routeStatus)
		c.started = c.Now()
	}
	entry := c.routes[id]
	if entry == nil {
		entry = &routeStatus{}
		c.routes[id] = entry
	}
	return entry, c.started
}

// Observe checks only the relevant route and coalesces concurrent observers
// on that route. Candidates must come from enabled outbound configurations.
func (c *NetworkCheck) Observe(ctx context.Context, route string, targets func(context.Context) []httpx.ProbeTarget) NetworkStatus {
	return c.observe(ctx, route, targets, func(ctx context.Context, target httpx.ProbeTarget) httpx.ProbeResult {
		return target.Probe(ctx)
	})
}

func (c *NetworkCheck) observe(ctx context.Context, route string, targets func(context.Context) []httpx.ProbeTarget,
	probe func(context.Context, httpx.ProbeTarget) httpx.ProbeResult) NetworkStatus {
	entry, started := c.route(route)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	now := c.Now()
	if !entry.checked.IsZero() && now.Sub(entry.checked) < networkCache {
		return entry.NetworkStatus
	}
	status := NetworkStatus{State: "unknown", Reason: "insufficient_independent_hosts", Resumed: entry.Resumed}
	if status.Resumed.IsZero() {
		status.Resumed = started
	}
	if entry.addresses == nil {
		entry.addresses = make(map[string][]netip.Addr)
	}
	type failure struct {
		ips    []netip.Addr
		reason httpx.ProbeReason
	}
	domains := make(map[string]bool)
	var failures []failure
	eligible := 0
	var resolved [][]netip.Addr
	independent, independentAddresses := false, false
	for _, target := range targets(ctx) {
		if target.Route() != route {
			continue
		}
		domain, err := publicsuffix.EffectiveTLDPlusOne(target.Host())
		if err != nil || domains[domain] {
			continue
		}
		domains[domain] = true
		result := probe(ctx, target)
		if result.Reason != httpx.ProbeExcluded {
			eligible++
		}
		addresses := result.Addresses
		if len(addresses) != 0 {
			for _, prev := range resolved {
				if disjointAddresses(prev, addresses) {
					independentAddresses = true
				}
			}
			resolved = append(resolved, addresses)
			entry.addresses[target.Host()] = addresses
		} else if result.Reason == httpx.ProbeDNS {
			addresses = entry.addresses[target.Host()]
		}
		switch result.Reason {
		case httpx.ProbeOK:
			status.State, status.Reason = "healthy", ""
		case httpx.ProbeProxyAuth:
			status.Reason = string(result.Reason)
		case httpx.ProbeProxyTarget, httpx.ProbeRemoteDNS:
			if status.Reason != string(httpx.ProbeProxyAuth) {
				status.Reason = string(result.Reason)
			}
		case httpx.ProbeDNS, httpx.ProbeConnect, httpx.ProbeTLS:
			for _, prev := range failures {
				if route != "direct" || disjointAddresses(prev.ips, addresses) {
					independent = true
				}
			}
			failures = append(failures, failure{ips: addresses, reason: result.Reason})
		}
		// Keep two direct address sets when available, even when the first
		// target answered. They are evidence if the next round loses DNS.
		if len(domains) >= networkHosts || (status.State == "healthy" && (route != "direct" || independentAddresses)) {
			break
		}
	}
	if ctx.Err() != nil && status.State != "healthy" {
		return entry.NetworkStatus
	}
	if independent && len(failures) == eligible && status.State != "healthy" {
		status.State, status.Reason = "degraded", "connect"
		for _, failed := range failures {
			switch failed.reason {
			case httpx.ProbeDNS:
				status.Reason = "dns"
			case httpx.ProbeTLS:
				if status.Reason != "dns" {
					status.Reason = "tls"
				}
			}
		}
	}
	if entry.Degraded() && !status.Degraded() {
		status.Resumed = c.Now()
	}
	entry.NetworkStatus, entry.checked = status, c.Now()
	series.NetworkChecked(route != "direct", status.State, status.Reason)
	return status
}

func disjointAddresses(a, b []netip.Addr) bool {
	return len(a) != 0 && len(b) != 0 && !slices.ContainsFunc(a, func(ip netip.Addr) bool {
		return slices.Contains(b, ip)
	})
}

func (c *NetworkCheck) Run(context.Context) ([]Issue, error) {
	c.mu.Lock()
	routes := make(map[string]*routeStatus, len(c.routes))
	for route, entry := range c.routes {
		routes[route] = entry
	}
	c.mu.Unlock()
	var issues []Issue
	if c.ClientDisconnected != nil && c.ClientDisconnected() {
		issues = append(issues, Issue{Subject: "torrent", Code: "torrent_client_disconnected", Severity: SeverityWarning})
	}
	for route, entry := range routes {
		entry.mu.Lock()
		status, checked := entry.NetworkStatus, entry.checked
		entry.mu.Unlock()
		if status.State == "" || c.Now().Sub(checked) > 2*networkCache || status.State == "healthy" {
			continue
		}
		code, severity := "network_unknown", SeverityInfo
		if status.Degraded() {
			code, severity = "network_degraded", SeverityWarning
		}
		issues = append(issues, Issue{Subject: route, Code: code, Severity: severity,
			Args: map[string]any{"reason": status.Reason}})
	}
	return issues, nil
}

// Cached returns the recent observation without creating any network traffic.
func (c *NetworkCheck) Cached(route string) NetworkStatus {
	entry, _ := c.route(route)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if c.Now().Sub(entry.checked) >= networkCache {
		return NetworkStatus{}
	}
	return entry.NetworkStatus
}
