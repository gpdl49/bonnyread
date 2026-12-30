package httpx

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

type ProbeReason string

const (
	ProbeOK              ProbeReason = "healthy"
	ProbeDNS             ProbeReason = "dns"
	ProbeDNSInconclusive ProbeReason = "dns_inconclusive"
	ProbeConnect         ProbeReason = "connect"
	ProbeTLS             ProbeReason = "tls"
	ProbeProxyAuth       ProbeReason = "proxy_auth"
	ProbeProxyTarget     ProbeReason = "proxy_target"
	ProbeExcluded        ProbeReason = "excluded"
)

type ProbeResult struct {
	Reason    ProbeReason
	Addresses []netip.Addr
}

// ProbeTarget contains only the destination and the outbound policy used to
// open its connection. Paths, queries and user info never reach the probe.
type ProbeTarget struct {
	origin *url.URL
	policy Policy
	route  string
}

func NewProbeTarget(raw string, policy Policy, route string) (ProbeTarget, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ProbeTarget{}, false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	// Exclude obvious local names even before resolving a destination.
	if ip, err := netip.ParseAddr(host); err == nil {
		if !publicIP(ip.Unmap()) {
			return ProbeTarget{}, false
		}
	} else if !strings.Contains(host, ".") || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".lan") || host == "home.arpa" || strings.HasSuffix(host, ".home.arpa") {
		return ProbeTarget{}, false
	}
	origin := &url.URL{Scheme: u.Scheme, Host: u.Host}
	if policy.Proxy == nil && policy.allowsPrivate() && policy.EnvironmentProxy {
		p, err := http.ProxyFromEnvironment(&http.Request{URL: origin})
		if err != nil {
			return ProbeTarget{}, false
		}
		if p != nil {
			kind := "http"
			if p.Scheme == "socks5" || p.Scheme == "socks5h" {
				kind, p.Scheme = "socks5", "socks5"
			}
			value := &Proxy{Kind: kind}
			if p.User != nil {
				value.Username = p.User.Username()
				value.Password, _ = p.User.Password()
			}
			p.User = nil
			value.URL = p.String()
			policy.Proxy, route = value, "environment:"+p.Host
		}
	}
	if policy.Proxy == nil {
		route = "direct"
	}
	return ProbeTarget{origin: origin, policy: policy, route: route}, true
}

func (t ProbeTarget) Host() string {
	return strings.ToLower(strings.TrimSuffix(t.origin.Hostname(), "."))
}
func (t ProbeTarget) Route() string { return t.route }

// Probe opens a connection and, for HTTPS, completes TLS under the service
// policy. It sends no application request to the target.
func (t ProbeTarget) Probe(ctx context.Context) ProbeResult {
	return t.probe(ctx, net.DefaultResolver.LookupNetIP)
}

func (t ProbeTarget) probe(ctx context.Context, lookup func(context.Context, string, string) ([]netip.Addr, error)) ProbeResult {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	client, err := New(t.policy)
	if err != nil {
		return ProbeResult{Reason: ProbeExcluded}
	}
	dial, err := Dialer(t.policy.Proxy, t.policy.RootCAs)
	if err != nil {
		return ProbeResult{Reason: ProbeExcluded}
	}
	port := t.origin.Port()
	if port == "" {
		port = "80"
		if t.origin.Scheme == "https" {
			port = "443"
		}
	}
	host := t.Host()
	addresses := []string{host}
	result := ProbeResult{Reason: ProbeConnect}
	private := t.policy.allowsPrivate()
	// Admin-configured proxy routes resolve names inside the proxy, as
	// normal requests do. An apparently public name can resolve privately
	// there, which can make the route appear healthy.
	if t.policy.Proxy == nil || !private {
		ips, err := lookup(ctx, "ip", host)
		if err != nil {
			return ProbeResult{Reason: probeDNSReason(err)}
		}
		addresses = addresses[:0]
		var haveV4, haveV6 bool
		for _, addr := range ips {
			ip := addr.Unmap()
			if !publicIP(ip) {
				continue
			}
			result.Addresses = append(result.Addresses, ip)
			switch {
			case ip.Is4() && !haveV4:
				haveV4 = true
				addresses = append(addresses, ip.String())
			case ip.Is6() && !haveV6:
				haveV6 = true
				addresses = append(addresses, ip.String())
			}
		}
		if len(addresses) == 0 {
			return ProbeResult{Reason: ProbeExcluded}
		}
	}
	result.Reason = raceProbeAddresses(ctx, addresses, func(ctx context.Context, address string) ProbeReason {
		return t.probeAddress(ctx, dial, net.JoinHostPort(address, port), client.transport.TLSClientConfig)
	})
	return result
}

func (t ProbeTarget) probeAddress(ctx context.Context, dial dialFunc, address string, config *tls.Config) ProbeReason {
	conn, err := dial(ctx, "tcp", address)
	if err != nil {
		return probeDialReason(err, t.policy.Proxy)
	}
	defer conn.Close()
	if t.origin.Scheme == "https" {
		config := config.Clone()
		config.ServerName = t.Host()
		if err := tls.Client(conn, config).HandshakeContext(ctx); err != nil {
			return ProbeTLS
		}
	}
	return ProbeOK
}

// raceProbeAddresses tries the preferred address first and starts the other
// family after a short head start. A fast refusal skips the remaining delay.
func raceProbeAddresses(ctx context.Context, addresses []string, probe func(context.Context, string) ProbeReason) ProbeReason {
	if len(addresses) == 1 {
		return probe(ctx, addresses[0])
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan ProbeReason, 2)
	start := func(address string) {
		go func() { results <- probe(ctx, address) }()
	}
	start(addresses[0])
	stagger := time.NewTimer(300 * time.Millisecond)
	defer stagger.Stop()

	var first ProbeReason
	select {
	case <-ctx.Done():
		return ProbeConnect
	case first = <-results:
		if first == ProbeOK {
			return first
		}
	case <-stagger.C:
	}
	start(addresses[1])
	for {
		select {
		case <-ctx.Done():
			if first != "" {
				return first
			}
			return ProbeConnect
		case next := <-results:
			if next == ProbeOK {
				return next
			}
			if first != "" {
				switch first {
				case ProbeProxyAuth, ProbeProxyTarget, ProbeDNSInconclusive:
					return first
				default:
					return next
				}
			}
			first = next
		}
	}
}

func probeDNSReason(err error) ProbeReason {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		if !dns.IsNotFound && (dns.IsTimeout || dns.IsTemporary) {
			return ProbeDNS
		}
		return ProbeDNSInconclusive
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ProbeDNS
	}
	return ProbeDNSInconclusive
}

func probeDialReason(err error, proxy *Proxy) ProbeReason {
	var dns *net.DNSError
	switch {
	case errors.Is(err, errProxyAuth):
		return ProbeProxyAuth
	case errors.Is(err, errProxyUnreachable):
		return ProbeConnect
	case errors.Is(err, errProxyTarget):
		return ProbeProxyTarget
	case errors.Is(err, errProxyTLS):
		return ProbeTLS
	case errors.As(err, &dns):
		// Target names are resolved before dialing or by the proxy. A
		// DNS error here means the configured proxy could not be reached.
		return ProbeDNS
	}
	if proxy != nil && proxy.Kind == "socks5" {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "socks connect" {
			// x/net wraps SOCKS negotiation errors with a net.OpError.
			// Its auth outcomes have no exported sentinel; only compare its
			// fixed errors and never include the peer input in the result.
			switch op.Err.Error() {
			case "no acceptable authentication methods", "username/password authentication failed":
				return ProbeProxyAuth
			case "unknown error general SOCKS server failure", "unknown error network unreachable",
				"unknown error host unreachable", "unknown error connection refused", "unknown error TTL expired":
				return ProbeConnect
			}
			var dial *net.OpError
			if !errors.As(op.Err, &dial) {
				return ProbeProxyTarget
			}
		}
	}
	return ProbeConnect
}
