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
	ProbeOK          ProbeReason = "healthy"
	ProbeDNS         ProbeReason = "dns"
	ProbeConnect     ProbeReason = "connect"
	ProbeTLS         ProbeReason = "tls"
	ProbeProxyAuth   ProbeReason = "proxy_auth"
	ProbeProxyTarget ProbeReason = "proxy_target"
	ProbeExcluded    ProbeReason = "excluded"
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
			return ProbeResult{Reason: ProbeDNS}
		}
		addresses = addresses[:0]
		for _, addr := range ips {
			ip := addr.Unmap()
			if publicIP(ip) {
				addresses = append(addresses, ip.String())
				result.Addresses = append(result.Addresses, ip)
			}
		}
		if len(addresses) == 0 {
			return ProbeResult{Reason: ProbeExcluded}
		}
	}
	for _, address := range addresses {
		conn, err := dial(ctx, "tcp", net.JoinHostPort(address, port))
		if err != nil {
			result.Reason = probeDialReason(err, t.policy.Proxy)
			continue
		}
		if t.origin.Scheme == "https" {
			config := client.transport.TLSClientConfig.Clone()
			config.ServerName = host
			err = tls.Client(conn, config).HandshakeContext(ctx)
		}
		_ = conn.Close()
		if err == nil {
			result.Reason = ProbeOK
			return result
		}
		result.Reason = ProbeTLS
	}
	return result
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
