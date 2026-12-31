package httpx

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/gpdl49/bonnyread/internal/platform/httpx/testproxy"
)

func testClient(t *testing.T, policy Policy) *Client {
	t.Helper()
	client, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func testGet(t *testing.T, client *Client, endpoint string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if resp != nil {
		t.Cleanup(func() { _ = resp.Body.Close() })
	}
	return resp, err
}

func TestSafeDiagnosticsAndOutboundMetrics(t *testing.T) {
	const querySecret = "synthetic-query-key"
	const headerSecret = "synthetic-header-key"
	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apikey") != querySecret || r.Header.Get("X-Api-Key") != headerSecret {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Location", "https://example.invalid/"+querySecret)
		w.WriteHeader(http.StatusFound)
	}))
	defer upstream.Close()

	registry := prometheus.NewRegistry()
	metrics := NewMetrics()
	metrics.Register(registry)
	client := testClient(t, Policy{
		Purpose: "indexer", Host: "fixture.local", Class: AdminConfigured,
		Logger: logger, Metrics: metrics, MaxRedirects: 1,
	})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, upstream.URL+"/private?apikey="+querySecret, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Api-Key", headerSecret)
	_, err = client.Do(req)
	if !errors.Is(err, ErrRedirect) {
		t.Fatalf("want redirect denied, got %v", err)
	}
	surfaces := log.String() + err.Error()
	for _, value := range []string{querySecret, headerSecret, "/private", "example.invalid"} {
		if strings.Contains(surfaces, value) {
			t.Fatalf("outbound diagnostics include %q", value)
		}
	}
	if !strings.Contains(log.String(), `"purpose":"indexer","host":"fixture.local"`) {
		t.Fatal("structured request diagnostics missing")
	}
	families, err := registry.Gather()
	if err != nil || len(families) != 2 {
		t.Fatalf("gathered %d metric families: %v", len(families), err)
	}
	for _, family := range families {
		if len(family.Metric) != 1 {
			t.Fatalf("unexpected series in %s", family.GetName())
		}
		series := family.Metric[0]
		labels := map[string]string{}
		for _, pair := range series.Label {
			labels[pair.GetName()] = pair.GetValue()
		}
		if labels["target"] != "fixture.local" || labels["target_type"] != "indexer" || labels["status_class"] != "error" {
			t.Fatalf("unexpected labels: %v", labels)
		}
		if series.GetCounter().GetValue()+float64(series.GetHistogram().GetSampleCount()) != 1 {
			t.Fatalf("unexpected observation count in %s", family.GetName())
		}
	}
}

func TestResponseSizeLimitAfterDecompression(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		defer gz.Close()
		_, _ = io.WriteString(gz, strings.Repeat("b", 128))
	}))
	defer upstream.Close()

	for _, cap := range []int64{64, 128} {
		t.Run(fmt.Sprint(cap), func(t *testing.T) {
			client := testClient(t, Policy{Class: AdminConfigured, MaxResponseBytes: cap})
			resp, err := testGet(t, client, upstream.URL)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			if int64(len(body)) != cap || errors.Is(err, ErrResponseTooLarge) != (cap < 128) {
				t.Fatalf("read %d bytes with error %v", len(body), err)
			}
		})
	}
}

func TestRedirectPolicy(t *testing.T) {
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Referer") != "" {
			t.Error("redirect sent a referrer")
		}
		http.Redirect(w, r, "/next", http.StatusFound)
	}))
	defer upstream.Close()
	manual := testClient(t, Policy{Class: AdminConfigured})
	resp, err := testGet(t, manual, upstream.URL+"/start?apikey=synthetic")
	if err != nil || resp.StatusCode != http.StatusFound || requests.Load() != 1 {
		t.Fatalf("manual redirect: %d requests, %v", requests.Load(), err)
	}
	requests.Store(0)
	follow := testClient(t, Policy{Class: AdminConfigured, MaxRedirects: 2})
	if _, err := testGet(t, follow, upstream.URL+"/start?apikey=synthetic"); !errors.Is(err, ErrRedirect) || requests.Load() != 3 {
		t.Fatalf("bounded redirect: %d requests, %v", requests.Load(), err)
	}
}

func TestUntrustedLoopbackAndRequestTimeout(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer upstream.Close()
	untrusted := testClient(t, Policy{Timeout: time.Second})
	if _, err := testGet(t, untrusted, upstream.URL); !errors.Is(err, ErrDestination) {
		t.Fatalf("loopback destination: %v", err)
	}
	trusted := testClient(t, Policy{Class: AdminConfigured, Timeout: 50 * time.Millisecond})
	if _, err := testGet(t, trusted, upstream.URL); err == nil {
		t.Fatal("request unexpectedly completed")
	}
}

func TestHTTPConnectProxy(t *testing.T) {
	const username, password = "synthetic-proxy-user", "synthetic-proxy-pass"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("proxy credentials forwarded to upstream")
		}
		fmt.Fprint(w, "through proxy")
	}))
	defer upstream.Close()
	origin, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != origin.Host {
			t.Error("unexpected proxy request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		expected := &http.Request{Header: http.Header{}}
		expected.SetBasicAuth(username, password)
		if r.Header.Get("Proxy-Authorization") != expected.Header.Get("Authorization") {
			t.Error("missing proxy credential")
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		conn, stream, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = stream.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = stream.Flush()

		upstreamRequest, err := http.ReadRequest(stream.Reader)
		if err != nil {
			t.Error(err)
			return
		}
		defer upstreamRequest.Body.Close()
		upstreamRequest.URL.Scheme, upstreamRequest.URL.Host, upstreamRequest.RequestURI = "http", origin.Host, ""
		response, err := http.DefaultTransport.RoundTrip(upstreamRequest)
		if err != nil {
			t.Error(err)
			return
		}
		defer response.Body.Close()
		_ = response.Write(conn)
	}))
	defer proxy.Close()

	client := testClient(t, Policy{Class: AdminConfigured, Proxy: &Proxy{
		Kind: "http", URL: proxy.URL, Username: username, Password: password,
	}})
	response, err := testGet(t, client, upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil || string(body) != "through proxy" {
		t.Fatalf("proxy response %q: %v", body, err)
	}
}

func TestTLSVerificationAndPin(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	untrusted := testClient(t, Policy{Class: AdminConfigured})
	if _, err := testGet(t, untrusted, upstream.URL); !errors.Is(err, ErrRequest) {
		t.Fatalf("untrusted TLS connection: %v", err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(upstream.Certificate())
	pin := sha256.Sum256(upstream.Certificate().RawSubjectPublicKeyInfo)
	client := testClient(t, Policy{Class: AdminConfigured, RootCAs: roots, SPKIPin: &pin})
	if response, err := testGet(t, client, upstream.URL); err != nil || response.StatusCode != http.StatusNoContent {
		t.Fatalf("custom trust with correct pin: %v", err)
	}
	wrong := [sha256.Size]byte{1}
	client = testClient(t, Policy{Class: AdminConfigured, RootCAs: roots, SPKIPin: &wrong})
	if _, err := testGet(t, client, upstream.URL); !errors.Is(err, ErrRequest) {
		t.Fatalf("wrong pin connection: %v", err)
	}
}

func TestSOCKS5Proxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "through SOCKS5")
	}))
	defer upstream.Close()
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := testClient(t, Policy{Class: AdminConfigured, Proxy: &Proxy{
		Kind: "socks5", URL: testproxy.New(t, "socks5", target.Host, target.Host),
	}})
	resp, err := testGet(t, client, upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "through SOCKS5" {
		t.Fatalf("SOCKS5 response %q: %v", body, err)
	}
	resp.Body.Close()
	client.CloseIdleConnections()
}

func TestRetryReservesEveryAttemptAndLeavesPOSTAlone(t *testing.T) {
	var slots, gets, posts atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch gets.Add(1) {
		case 1:
			w.WriteHeader(http.StatusBadGateway)
		case 2:
			w.WriteHeader(http.StatusRequestTimeout)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer receiver.Close()
	client := testClient(t, Policy{Class: AdminConfigured, BeforeRequest: func(context.Context) error {
		slots.Add(1)
		return nil
	}})
	response, err := testGet(t, client, receiver.URL)
	if err != nil || response.StatusCode != http.StatusNoContent || gets.Load() != 3 || slots.Load() != 3 {
		t.Fatalf("GET: %d requests, %d reservations, %v", gets.Load(), slots.Load(), err)
	}
	post, err := http.NewRequestWithContext(t.Context(), http.MethodPost, receiver.URL, strings.NewReader("test"))
	if err != nil {
		t.Fatal(err)
	}
	response, err = client.Do(post)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if posts.Load() != 1 || slots.Load() != 4 || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("POST: %d requests, %d total reservations, status %d", posts.Load(), slots.Load(), response.StatusCode)
	}
}

func TestProxyChecksPublicDestinationAtDialTime(t *testing.T) {
	const publicTarget = "192.0.2.1:80"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != publicTarget {
			t.Errorf("HTTP host changed in proxy tunnel: %s", r.Host)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(upstream.Close)

	for _, kind := range []string{"http", "socks5"} {
		t.Run(kind, func(t *testing.T) {
			proxyURL := testproxy.New(t, kind, publicTarget, strings.TrimPrefix(upstream.URL, "http://"))
			client := testClient(t, Policy{Class: Untrusted, Proxy: &Proxy{Kind: kind, URL: proxyURL}})
			res, err := testGet(t, client, "http://"+publicTarget)
			if err != nil || res.StatusCode != http.StatusNoContent {
				t.Fatalf("public address did not go through the proxy: %v", err)
			}
			if _, err := testGet(t, client, upstream.URL); !errors.Is(err, ErrDestination) {
				t.Fatalf("private address must be rejected before reaching the proxy: %v", err)
			}
		})
	}
}

func TestPublicDialerRejectsResolvedLoopback(t *testing.T) {
	dial := publicDialer(func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("dialed a non-public DNS answer")
		return nil, nil
	})
	if _, err := dial(t.Context(), "tcp", "localhost:443"); !errors.Is(err, ErrDestination) {
		t.Fatalf("local DNS answer: %v", err)
	}
}
