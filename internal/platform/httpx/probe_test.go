package httpx

import (
	"bufio"
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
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
					if req.Method != http.MethodConnect || req.Host != "192.0.2.42:80" ||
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
			target, ok := NewProbeTarget("http://192.0.2.42/ignored?secret=ignored", Policy{Class: AdminConfigured, Proxy: proxy}, "fixture")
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

func TestProbeSkipsUnverifiedRemoteDNS(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	proxy := &Proxy{Kind: "socks5", URL: "socks5://" + listener.Addr().String()}
	target, ok := NewProbeTarget("https://configured.example", Policy{Class: AdminConfigured, Proxy: proxy}, "fixture")
	if !ok {
		t.Fatal("configured target excluded")
	}
	result := target.probe(t.Context(), func(_ context.Context, _, host string) ([]netip.Addr, error) {
		t.Errorf("unexpected local lookup: %q", host)
		return nil, fmt.Errorf("unexpected lookup")
	})
	if result.Reason != ProbeRemoteDNS {
		t.Fatalf("probe = %+v, want remote DNS unverified", result)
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
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprint("reject=", reject), func(t *testing.T) {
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
				done <- socksProbeFixture(conn, reject)
			}()
			proxy := &Proxy{Kind: "socks5", URL: "socks5://" + listener.Addr().String(), Username: "test", Password: "fixture"}
			target, ok := NewProbeTarget("http://192.0.2.42", Policy{Class: AdminConfigured, Proxy: proxy}, "fixture")
			if !ok {
				t.Fatal("configured target excluded")
			}
			want := ProbeOK
			if reject {
				want = ProbeProxyAuth
			}
			if got := target.Probe(t.Context()); got.Reason != want {
				t.Errorf("probe = %+v, want %v", got, want)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func socksProbeFixture(conn net.Conn, reject bool) error {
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
	if _, err := conn.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 0}); err != nil {
		return err
	}
	var data [1]byte
	if _, err := conn.Read(data[:]); err != io.EOF {
		return fmt.Errorf("received data in the SOCKS tunnel: %v", err)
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
