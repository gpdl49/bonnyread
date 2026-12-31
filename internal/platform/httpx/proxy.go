package httpx

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	errProxyUnreachable = errors.New("outbound proxy could not reach target")
	errProxyAuth        = errors.New("outbound proxy authentication rejected")
	errProxyTarget      = errors.New("outbound proxy CONNECT rejected")
	errProxyTLS         = errors.New("outbound proxy TLS failed")
)

type Proxy struct {
	Kind     string
	URL      string
	Username string
	Password string
}

// EnvironmentProxyFor resolves the process proxy for a configured URL.
func EnvironmentProxyFor(target *url.URL) (*Proxy, error) {
	u, err := http.ProxyFromEnvironment(&http.Request{URL: target})
	if err != nil {
		return nil, errors.New("outbound environment proxy is unavailable")
	}
	if u == nil {
		return nil, nil
	}
	copyURL := *u
	p := &Proxy{Kind: "http"}
	if copyURL.Scheme == "socks5" || copyURL.Scheme == "socks5h" {
		p.Kind, copyURL.Scheme = "socks5", "socks5"
	}
	if copyURL.User != nil {
		p.Username = copyURL.User.Username()
		p.Password, _ = copyURL.User.Password()
		copyURL.User = nil
	}
	p.URL = copyURL.String()
	return p, nil
}

func (p Proxy) Validate() error {
	_, err := p.url()
	return err
}

func (p Proxy) url() (*url.URL, error) {
	u, err := url.Parse(p.URL)
	if err != nil || u.Opaque != "" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		strings.ContainsAny(p.URL+p.Username+p.Password, "\r\n\t\x00") {
		return nil, errors.New("invalid outbound proxy address or credentials")
	}
	switch p.Kind {
	case "http":
		if u.Scheme != "http" && u.Scheme != "https" {
			return nil, errors.New("HTTP proxy requires an HTTP or HTTPS address")
		}
	case "socks5":
		if u.Scheme != "socks5" {
			return nil, errors.New("SOCKS5 proxy requires a socks5 address")
		}
	default:
		return nil, errors.New("invalid outbound proxy kind")
	}
	if p.Password != "" && p.Username == "" {
		return nil, errors.New("outbound proxy password requires a username")
	}
	if p.Kind == "socks5" && (len(p.Username) > 255 || len(p.Password) > 255) {
		return nil, errors.New("SOCKS5 credentials exceed 255 bytes")
	}
	if p.Username != "" {
		u.User = url.UserPassword(p.Username, p.Password)
	}
	return u, nil
}

func connectProxy(ctx context.Context, dial dialFunc, network string, proxy *url.URL, roots *x509.CertPool) (net.Conn, error) {
	port := proxy.Port()
	if port == "" {
		port = "80"
		if proxy.Scheme == "https" {
			port = "443"
		}
	}
	addr := net.JoinHostPort(proxy.Hostname(), port)
	conn, err := dial(ctx, network, addr)
	if err != nil || proxy.Scheme != "https" {
		return conn, err
	}
	secured := tls.Client(conn, &tls.Config{
		ServerName: proxy.Hostname(), RootCAs: roots, MinVersion: tls.VersionTLS12,
	})
	if err := secured.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, errProxyTLS
	}
	return secured, nil
}

func connectDialer(dial dialFunc, proxy *url.URL, roots *x509.CertPool) dialFunc {
	return func(ctx context.Context, network, destination string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		raw, err := connectProxy(ctx, dial, network, proxy, roots)
		if err != nil {
			return nil, err
		}
		conn := raw
		success := false
		defer func() {
			if !success {
				_ = raw.Close()
			}
		}()
		stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
		defer stop()
		deadline, _ := ctx.Deadline()
		if err := raw.SetDeadline(deadline); err != nil {
			return nil, err
		}
		req := &http.Request{
			Method: http.MethodConnect, URL: &url.URL{Host: destination}, Host: destination, Header: http.Header{},
		}
		if proxy.User != nil {
			password, _ := proxy.User.Password()
			auth := base64.StdEncoding.EncodeToString([]byte(proxy.User.Username() + ":" + password))
			req.Header.Set("Proxy-Authorization", "Basic "+auth)
		}
		if err := req.Write(conn); err != nil {
			return nil, err
		}
		// Read only the CONNECT headers with a fixed memory bound. Preserve
		// any tunneled data already buffered by the reader.
		header := &connectHeaderReader{Conn: conn, remaining: 32 << 10}
		reader := bufio.NewReader(header)
		resp, err := http.ReadResponse(reader, req)
		if err != nil {
			return nil, errProxyTarget
		}
		switch resp.StatusCode {
		case http.StatusOK:
		case http.StatusProxyAuthRequired:
			return nil, errProxyAuth
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return nil, errProxyUnreachable
		default:
			return nil, errProxyTarget
		}
		header.tunneled = true
		if !stop() {
			return nil, ctx.Err()
		}
		if err := raw.SetDeadline(time.Time{}); err != nil {
			return nil, err
		}
		success = true
		return &tunnelConn{Conn: conn, reader: reader}, nil
	}
}

type connectHeaderReader struct {
	net.Conn
	remaining int
	tunneled  bool
}

func (r *connectHeaderReader) Read(p []byte) (int, error) {
	if r.tunneled {
		return r.Conn.Read(p)
	}
	if r.remaining == 0 {
		return 0, errors.New("outbound proxy response headers are too large")
	}
	n, err := r.Conn.Read(p[:min(len(p), r.remaining)])
	r.remaining -= n
	return n, err
}

type tunnelConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *tunnelConn) Read(p []byte) (int, error) { return c.reader.Read(p) }
