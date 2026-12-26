package httpx

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"time"

	"golang.org/x/net/proxy"
)

// Dialer returns a TCP dialer for long-lived non-HTTP connections (IRC,
// ACQ-116) through an outbound proxy: an HTTP proxy tunnels with CONNECT, a
// SOCKS5 proxy with the SOCKS5 protocol. A nil proxy dials directly. The
// destinations are administrator-configured, so private addresses are
// allowed, as for AdminConfigured HTTP clients.
func Dialer(p *Proxy, roots *x509.CertPool) (func(ctx context.Context, network, address string) (net.Conn, error), error) {
	direct := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	if p == nil {
		return direct.DialContext, nil
	}
	u, err := p.url()
	if err != nil {
		return nil, err
	}
	if u.Scheme != "socks5" {
		return connectDialer(direct.DialContext, u, roots), nil
	}
	var auth *proxy.Auth
	if u.User != nil {
		password, _ := u.User.Password()
		auth = &proxy.Auth{User: u.User.Username(), Password: password}
	}
	socks, err := proxy.SOCKS5("tcp", u.Host, auth, direct)
	if err != nil {
		return nil, err
	}
	contextual, ok := socks.(proxy.ContextDialer)
	if !ok {
		return nil, errors.New("SOCKS5 dialer does not support contexts")
	}
	return contextual.DialContext, nil
}
