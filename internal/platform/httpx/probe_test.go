package httpx

import (
	"bufio"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/httpx/testproxy"
)

func TestProbeConnectProxyAuthenticationAndNoTargetData(t *testing.T) {
	ctx := t.Context()
	noLookup := func(_ context.Context, _, host string) ([]netip.Addr, error) {
		t.Errorf("unexpected local lookup of %q", host)
		return nil, fmt.Errorf("unexpected lookup")
	}
	for _, tc := range []struct {
		name   string
		reply  string
		reason ProbeReason
	}{
		{"accepted", "200 Connection Established", ProbeOK},
		{"wrong credentials", "407 Proxy Authentication Required", ProbeProxyAuth},
		{"target refused", "403 Forbidden", ProbeProxyTarget},
		{"gateway failure", "502 Bad Gateway", ProbeConnect},
		{"gateway unavailable", "503 Service Unavailable", ProbeConnect},
		{"gateway timeout", "504 Gateway Timeout", ProbeConnect},
		{"unreachable", "", ProbeConnect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			done := make(chan error, 1)
			if tc.reply == "" {
				_ = listener.Close()
			} else {
				go func() {
					conn, err := listener.Accept()
					if err != nil {
						done <- err
						return
					}
					defer conn.Close()
					_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
					r := bufio.NewReader(conn)
					req, err := http.ReadRequest(r)
					if err != nil {
						done <- err
						return
					}
					if req.Method != http.MethodConnect || req.Host != "configured.example:80" ||
						req.Header.Get("Proxy-Authorization") != "Basic dGVzdDpmaXh0dXJl" ||
						req.Header.Get("Authorization") != "" || req.URL.RawQuery != "" {
						done <- fmt.Errorf("unexpected proxy negotiation")
						return
					}
					if _, err := fmt.Fprintf(conn, "HTTP/1.1 %s\r\n\r\n", tc.reply); err != nil {
						done <- err
						return
					}
					if _, err := r.ReadByte(); err != io.EOF {
						done <- fmt.Errorf("received data after proxy negotiation: %v", err)
						return
					}
					done <- nil
				}()
			}
			proxy := &Proxy{Kind: "http", URL: "http://" + listener.Addr().String(), Username: "test", Password: "fixture"}
			target, ok := NewProbeTarget("http://configured.example/ignored?secret=ignored", Policy{Class: AdminConfigured, Proxy: proxy}, "fixture")
			if !ok {
				t.Fatal("configured target excluded")
			}
			if got := target.probe(ctx, noLookup); got.Reason != tc.reason {
				t.Errorf("probe = %+v, want %v", got, tc.reason)
			}
			if tc.reply != "" {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestProbeExcludesLocalTargets(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "localhost", "service.localhost", "192.168.1.1", "[fe80::1]",
		"10.10.0.1", "169.254.1.10", "server", "host.lan", "host.local", "host.internal", "host.home.arpa"} {
		if _, ok := NewProbeTarget("https://"+host, Policy{Class: AdminConfigured}, "direct"); ok {
			t.Errorf("local host %q accepted", host)
		}
	}
	target, ok := NewProbeTarget("https://configured.example", Policy{Class: AdminConfigured}, "direct")
	if !ok {
		t.Fatal("configured target excluded")
	}
	result := target.probe(t.Context(), func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host != "configured.example" {
			t.Errorf("resolved %q, want configured.example", host)
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	})
	if result.Reason != ProbeExcluded {
		t.Fatalf("probe = %+v, want excluded without connecting", result)
	}
}

func TestProbeSOCKSAuthentication(t *testing.T) {
	for _, tc := range []struct {
		name         string
		authRejected bool
		reply        byte
		want         ProbeReason
	}{
		{"accepted", false, 0, ProbeOK},
		{"wrong credentials", true, 0, ProbeProxyAuth},
		{"general failure", false, 1, ProbeConnect},
		{"not allowed", false, 2, ProbeProxyTarget},
		{"network unreachable", false, 3, ProbeConnect},
		{"host unreachable", false, 4, ProbeConnect},
		{"connection refused", false, 5, ProbeConnect},
		{"TTL expired", false, 6, ProbeConnect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			done := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					done <- err
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
				done <- socksProbeFixture(conn, tc.authRejected, tc.reply)
			}()
			proxy := &Proxy{Kind: "socks5", URL: "socks5://" + listener.Addr().String(), Username: "test", Password: "fixture"}
			target, ok := NewProbeTarget("http://192.0.2.42", Policy{Class: AdminConfigured, Proxy: proxy}, "fixture")
			if !ok {
				t.Fatal("configured target excluded")
			}
			if got := target.Probe(t.Context()); got.Reason != tc.want {
				t.Errorf("probe = %+v, want %v", got, tc.want)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func socksProbeFixture(conn net.Conn, reject bool, reply byte) error {
	var greeting [4]byte
	if _, err := io.ReadFull(conn, greeting[:]); err != nil || greeting != [4]byte{5, 2, 0, 2} {
		return fmt.Errorf("unexpected SOCKS greeting: %v", err)
	}
	if _, err := conn.Write([]byte{5, 2}); err != nil {
		return err
	}
	var auth [14]byte
	if _, err := io.ReadFull(conn, auth[:]); err != nil || string(auth[:]) != "\x01\x04test\x07fixture" {
		return fmt.Errorf("unexpected SOCKS authentication message: %v", err)
	}
	if reject {
		_, err := conn.Write([]byte{1, 1})
		return err
	}
	if _, err := conn.Write([]byte{1, 0}); err != nil {
		return err
	}
	var request [10]byte
	if _, err := io.ReadFull(conn, request[:]); err != nil || request != [10]byte{5, 1, 0, 1, 192, 0, 2, 42, 0, 80} {
		return fmt.Errorf("unexpected SOCKS target: %v", err)
	}
	if _, err := conn.Write([]byte{5, reply, 0, 1, 127, 0, 0, 1, 0, 0}); err != nil {
		return err
	}
	var data [1]byte
	// The probe may close with part of the reply unread, which resets the
	// connection instead of ending it cleanly. Both mean no data was sent.
	n, err := conn.Read(data[:])
	if n != 0 || err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		return fmt.Errorf("SOCKS tunnel read %d bytes: %v", n, err)
	}
	return nil
}

func TestProbeWithPublicPolicyValidatesLocallyAndTunnelsTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the probe sent an HTTP request to the target")
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	const ip = "192.0.2.42"
	proxyURL := testproxy.New(t, "http", ip+":443", server.Listener.Addr().String())
	// The httptest certificate is issued to example.com. The CONNECT
	// destination must still be the separately validated public address.
	target, ok := NewProbeTarget("https://example.com/private?token=ignored", Policy{
		Class: Untrusted, RootCAs: roots, Proxy: &Proxy{Kind: "http", URL: proxyURL},
	}, "fixture")
	if !ok {
		t.Fatal("configured target excluded")
	}
	got := target.probe(t.Context(), func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host != "example.com" {
			t.Errorf("resolved %q, want example.com", host)
		}
		return []netip.Addr{netip.MustParseAddr(ip)}, nil
	})
	if got.Reason != ProbeOK {
		t.Fatalf("TLS handshake through checked tunnel = %+v", got)
	}
}

func TestProbeClassifiesDNSFailure(t *testing.T) {
	target, ok := NewProbeTarget("https://configured.example", Policy{}, "direct")
	if !ok {
		t.Fatal("configured target excluded")
	}
	for _, test := range []struct {
		err  *net.DNSError
		want ProbeReason
	}{
		{&net.DNSError{IsTimeout: true}, ProbeDNS},
		{&net.DNSError{IsTemporary: true, Err: "server misbehaving"}, ProbeDNS},
		{&net.DNSError{IsNotFound: true}, ProbeDNSInconclusive},
	} {
		got := target.probe(t.Context(), func(context.Context, string, string) ([]netip.Addr, error) {
			return nil, test.err
		})
		if got.Reason != test.want || len(got.Addresses) != 0 {
			t.Fatalf("DNS result %+v, want %s without addresses", got, test.want)
		}
	}
}

func TestProbeFallsBackFromHangingIPv6ToIPv4(t *testing.T) {
	target, ok := NewProbeTarget("http://configured.example", Policy{}, "direct")
	if !ok {
		t.Fatal("configured target excluded")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	v6Started, v6Cancelled, v4Closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	dial := func(ctx context.Context, _ string, addr string) (net.Conn, error) {
		switch addr {
		case "[2001:db8::1]:80":
			close(v6Started)
			<-ctx.Done()
			close(v6Cancelled)
			return nil, ctx.Err()
		case "192.0.2.1:80":
			<-v6Started
			conn, peer := net.Pipe()
			go func() {
				defer peer.Close()
				var b [1]byte
				if _, err := peer.Read(b[:]); err != io.EOF {
					t.Error("IPv4 probe sent application data")
				}
				close(v4Closed)
			}()
			return conn, nil
		default:
			return nil, fmt.Errorf("unexpected family address %q", addr)
		}
	}
	got := raceProbeAddresses(ctx, []string{"[2001:db8::1]:80", "192.0.2.1:80"}, func(ctx context.Context, addr string) ProbeReason {
		return target.probeAddress(ctx, dial, addr, nil)
	})
	if got != ProbeOK {
		t.Fatalf("probe returned %s with working IPv4", got)
	}
	for _, done := range []chan struct{}{v6Cancelled, v4Closed} {
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("probe failed to cancel or close a dial")
		}
	}
}

func TestProbeMissingProxyNameReportsDNSFailure(t *testing.T) {
	for _, proxy := range []Proxy{
		{Kind: "http", URL: "http://missing-proxy.invalid:8080"},
		{Kind: "socks5", URL: "socks5://missing-proxy.invalid:1080"},
	} {
		t.Run(proxy.Kind, func(t *testing.T) {
			target, ok := NewProbeTarget("http://configured.example", Policy{Class: AdminConfigured, Proxy: &proxy}, "fixture")
			if !ok {
				t.Fatal("configured target excluded")
			}
			failed := func(context.Context, string, string) (net.Conn, error) {
				dns := &net.DNSError{Name: "missing-proxy.invalid", IsNotFound: true}
				err := &net.OpError{Op: "dial", Net: "tcp", Err: dns}
				if proxy.Kind == "socks5" {
					err = &net.OpError{Op: "socks connect", Net: "tcp", Err: err}
				}
				return nil, err
			}
			if got := target.probeAddress(t.Context(), failed, "configured.example:80", nil); got != ProbeDNS {
				t.Fatalf("missing proxy name reported as %s, want %s", got, ProbeDNS)
			}
		})
	}
}
