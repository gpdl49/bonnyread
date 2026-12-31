// Package httpx applies outbound HTTP policy and records safe diagnostics.
package httpx

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
)

const DefaultUserAgent = "bonnyread/0.2.0 (+https://github.com/gpdl49/bonnyread)"

var (
	ErrResponseTooLarge = errors.New("outbound response exceeds the size limit")
	ErrRedirect         = errors.New("outbound redirect disallowed")
	ErrDestination      = errors.New("outbound destination disallowed")
	ErrRequest          = errors.New("outbound request failed")
	ErrResponse         = errors.New("outbound response could not be read")
)

type DestinationClass string

const (
	Untrusted       DestinationClass = "untrusted"
	AdminConfigured DestinationClass = "admin_configured"
	Plugin          DestinationClass = "plugin"
)

type Policy struct {
	Purpose string
	// Host is the bounded, configured metric label.
	Host                     string
	UseConfiguredRequestHost bool
	Timeout                  time.Duration
	MaxResponseBytes         int64
	ResponseHeaderTimeout    time.Duration
	DialTimeout              time.Duration
	TLSHandshakeTimeout      time.Duration
	IdleConnTimeout          time.Duration
	MaxRedirects             int // zero returns 3xx responses, positive follows same-origin hops
	DisableRetries           bool
	UserAgent                string
	Class                    DestinationClass
	PluginPrivateNetworks    bool
	Proxy                    *Proxy
	EnvironmentProxy         bool // compatibility for existing admin-configured callers
	// ProxyResolvesPublicNames preserves proxy-side DNS on a public-only route.
	// The client rejects local names and IP literals, but the proxy owns DNS.
	ProxyResolvesPublicNames bool
	RootCAs                  *x509.CertPool
	SPKIPin                  *[sha256.Size]byte
	Logger                   *slog.Logger
	Metrics                  *Metrics
	// TracePropagationOrigin opts one HTTP(S) origin into W3C traceparent.
	// An empty origin disables propagation.
	TracePropagationOrigin string
	// BeforeRequest reserves a caller-owned rate slot when required.
	BeforeRequest func(context.Context) error
}

func (p Policy) allowsPrivate() bool {
	return p.Class == AdminConfigured || (p.Class == Plugin && p.PluginPrivateNetworks)
}

type Client struct {
	policy      Policy
	client      *http.Client
	transport   *http.Transport
	traceOrigin *url.URL
}

func New(policy Policy) (*Client, error) {
	var traceOrigin *url.URL
	if policy.TracePropagationOrigin != "" {
		var err error
		traceOrigin, err = url.Parse(policy.TracePropagationOrigin)
		if err != nil || !validTarget(traceOrigin) || (traceOrigin.Path != "" && traceOrigin.Path != "/") ||
			traceOrigin.ForceQuery || traceOrigin.RawQuery != "" || traceOrigin.Fragment != "" {
			return nil, errors.New("trace propagation requires an HTTP(S) origin")
		}
	}
	if policy.Timeout <= 0 {
		policy.Timeout = 10 * time.Second
	}
	if policy.MaxResponseBytes <= 0 {
		policy.MaxResponseBytes = 8 << 20
	}
	if policy.DialTimeout <= 0 {
		policy.DialTimeout = 5 * time.Second
	}
	if policy.TLSHandshakeTimeout <= 0 {
		policy.TLSHandshakeTimeout = 5 * time.Second
	}
	if policy.IdleConnTimeout <= 0 {
		policy.IdleConnTimeout = 30 * time.Second
	}
	if policy.UserAgent == "" {
		policy.UserAgent = DefaultUserAgent
	}
	if policy.Logger == nil {
		policy.Logger = slog.Default()
	}
	if policy.Metrics == nil {
		policy.Metrics = DefaultMetrics
	}
	private := policy.allowsPrivate()
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: policy.RootCAs}
	if policy.SPKIPin != nil {
		pin := *policy.SPKIPin
		tlsConfig.VerifyConnection = func(cs tls.ConnectionState) error {
			if sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo) != pin {
				return errors.New("outbound TLS public key does not match pin")
			}
			return nil
		}
	}
	t := &http.Transport{
		DialContext:            (&net.Dialer{Timeout: policy.DialTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:        tlsConfig,
		ForceAttemptHTTP2:      true,
		MaxIdleConns:           32,
		IdleConnTimeout:        policy.IdleConnTimeout,
		ResponseHeaderTimeout:  policy.ResponseHeaderTimeout,
		TLSHandshakeTimeout:    policy.TLSHandshakeTimeout,
		ExpectContinueTimeout:  time.Second,
		MaxResponseHeaderBytes: 256 << 10,
	}
	if policy.Proxy != nil && !private && !policy.ProxyResolvesPublicNames {
		// Resolve and validate locally, then tunnel to that IP. HTTP Host and
		// TLS verification still use the original hostname.
		dial, err := Dialer(policy.Proxy, policy.RootCAs)
		if err != nil {
			return nil, err
		}
		t.DialContext = publicDialer(dial)
	} else if policy.Proxy != nil {
		u, err := policy.Proxy.url()
		if err != nil {
			return nil, err
		}
		if u.Scheme == "socks5" {
			t.Proxy = http.ProxyURL(u)
		} else {
			t.DialContext = connectDialer(t.DialContext, u, policy.RootCAs)
		}
	} else if !private {
		t.DialContext = publicDialer(t.DialContext)
	} else if policy.EnvironmentProxy {
		t.Proxy = http.ProxyFromEnvironment
	}
	h := &http.Client{Transport: t}
	h.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if policy.MaxRedirects == 0 {
			return http.ErrUseLastResponse
		}
		if len(via) > policy.MaxRedirects || !validTarget(req.URL) || !sameOrigin(req.URL, via[0].URL) ||
			(policy.ProxyResolvesPublicNames && !PublicHostname(req.URL.Hostname())) {
			return ErrRedirect
		}
		// The previous URL may carry an API key.
		req.Header.Del("Referer")
		return nil
	}
	return &Client{policy: policy, client: h, transport: t, traceOrigin: traceOrigin}, nil
}

func (c *Client) CloseIdleConnections() { c.transport.CloseIdleConnections() }

func validTarget(u *url.URL) bool {
	return u != nil && u.Opaque == "" && u.User == nil && u.Hostname() != "" && (u.Scheme == "http" || u.Scheme == "https")
}

func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Host, b.Host)
}

func (c *Client) Do(request *http.Request) (*http.Response, error) {
	if !validTarget(request.URL) || (c.policy.ProxyResolvesPublicNames && !PublicHostname(request.URL.Hostname())) {
		return nil, ErrDestination
	}
	ctx, cancel := context.WithTimeout(request.Context(), c.policy.Timeout)
	req := request.Clone(ctx)
	for name := range req.Header {
		switch http.CanonicalHeaderKey(name) {
		case "Traceparent", "Tracestate", "Baggage":
			delete(req.Header, name)
		}
	}
	host := c.policy.Host
	if c.policy.UseConfiguredRequestHost {
		host = req.URL.Hostname()
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", c.policy.UserAgent)
	}
	retries := 0
	if !c.policy.DisableRetries && (req.Method == http.MethodGet || req.Method == http.MethodHead) && req.Body == nil {
		retries = 2
	}

	for attempt := 0; ; attempt++ {
		if c.policy.BeforeRequest != nil {
			if err := c.policy.BeforeRequest(ctx); err != nil {
				cancel()
				return nil, err
			}
		}
		start := time.Now()
		var resp *http.Response
		var err error
		if telemetry.Enabled() {
			resp, err = c.traceAttempt(req)
		} else {
			resp, err = c.client.Do(req)
		}
		status, retry := classify(resp, err)
		elapsed := time.Since(start)
		c.policy.Metrics.observe(c.policy.Purpose, host, status, elapsed)
		c.policy.Logger.DebugContext(ctx, "outbound HTTP", "purpose", c.policy.Purpose,
			"host", host, "status_class", status, "duration", elapsed)
		if !retry || attempt >= retries || ctx.Err() != nil {
			if err != nil {
				failure := safeError(ctx, err)
				cancel()
				return nil, failure
			}
			resp.Body = &boundedBody{ReadCloser: resp.Body, left: c.policy.MaxResponseBytes, cancel: cancel}
			return resp, nil
		}
		delay := backoff(attempt, resp)
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= delay {
			if resp != nil {
				resp.Body = &boundedBody{ReadCloser: resp.Body, left: c.policy.MaxResponseBytes, cancel: cancel}
				return resp, nil
			}
			cancel()
			return nil, ErrRequest
		}
		if resp != nil {
			_ = resp.Body.Close()
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			err := ctx.Err()
			cancel()
			return nil, err
		case <-timer.C:
		}
	}
}

func classify(resp *http.Response, err error) (string, bool) {
	if err != nil {
		var dial *net.OpError
		return "error", errors.As(err, &dial) && dial.Op == "dial"
	}
	code := resp.StatusCode
	return strconv.Itoa(code/100) + "xx", code == 408 || (code >= 500 && code <= 599)
}

func safeError(ctx context.Context, err error) error {
	for _, allowed := range []error{ErrDestination, ErrRedirect} {
		if errors.Is(err, allowed) {
			return allowed
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// net/http errors wrap the full URL and can include proxy or peer input.
	return ErrRequest
}

func backoff(attempt int, resp *http.Response) time.Duration {
	delay := (100 * time.Millisecond) << attempt
	delay += rand.N(delay)
	if resp == nil {
		return delay
	}
	value := resp.Header.Get("Retry-After")
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 {
		return max(delay, time.Duration(min(seconds, 86400))*time.Second)
	}
	if date, err := http.ParseTime(value); err == nil {
		return max(delay, time.Until(date))
	}
	return delay
}

type boundedBody struct {
	io.ReadCloser
	left   int64
	cancel context.CancelFunc
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.left == 0 {
		var extra [1]byte
		n, err := b.ReadCloser.Read(extra[:])
		if n > 0 {
			return 0, ErrResponseTooLarge
		}
		return 0, safeReadError(err)
	}
	n, err := b.ReadCloser.Read(p[:min(int64(len(p)), b.left)])
	b.left -= int64(n)
	return n, safeReadError(err)
}

func safeReadError(err error) error {
	if err == nil || err == io.EOF {
		return err
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return ErrResponse
}

func (b *boundedBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return safeReadError(err)
}

type dialFunc func(context.Context, string, string) (net.Conn, error)

func publicDialer(dial dialFunc) dialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, ErrDestination
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		lastErr := ErrDestination
		for _, addr := range ips {
			ip := addr.Unmap()
			if !publicIP(ip) {
				continue
			}
			conn, err := dial(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}
		return nil, lastErr
	}
}

// PublicHostname rejects IP literals and names reserved for local use.
// DNS answers must also be checked whenever resolution is local.
func PublicHostname(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == "" && publicIP(ip.Unmap())
	}
	// Some proxy resolvers accept legacy numeric IPv4 spellings.
	lastLabel := host[strings.LastIndexByte(host, '.')+1:]
	if _, err := strconv.ParseUint(lastLabel, 10, 32); err == nil || strings.HasPrefix(lastLabel, "0x") {
		return false
	}
	return strings.Contains(host, ".") && !strings.ContainsAny(host, "%:") &&
		!strings.HasSuffix(host, ".localhost") && !strings.HasSuffix(host, ".local") &&
		!strings.HasSuffix(host, ".internal") && !strings.HasSuffix(host, ".lan") &&
		host != "home.arpa" && !strings.HasSuffix(host, ".home.arpa")
}

func publicIP(ip netip.Addr) bool {
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() &&
		!sharedIPv4.Contains(ip) && !reservedIPv4.Contains(ip) && !legacyIPv6.Contains(ip)
}

var (
	sharedIPv4   = netip.MustParsePrefix("100.64.0.0/10")
	reservedIPv4 = netip.MustParsePrefix("0.0.0.0/8")
	legacyIPv6   = netip.MustParsePrefix("::/96")
)
