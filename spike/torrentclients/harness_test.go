package torrentclients

import (
	"bytes"
	"context"
	"crypto/sha1" // BitTorrent v1 info hashes and piece checksums.
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/metainfo"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

const rawText = "D40-synthetic-daemon-text"

func synthetic(name string) fixture {
	// Two one-byte files, one piece, lexicographically sorted bencode keys.
	name = strings.NewReplacer("/", "-", " ", "-").Replace(name)
	piece := sha1.Sum([]byte("ab"))
	info := fmt.Sprintf("d5:filesld6:lengthi1e4:pathl5:a.bineed6:lengthi1e4:pathl5:b.bineee4:name%d:%s12:piece lengthi16384e6:pieces20:%s7:privatei1ee", len(name), name, piece[:])
	hash := sha1.Sum([]byte(info))
	announce := "http://127.0.0.1:1/announce"
	return fixture{
		data: fmt.Appendf(nil, "d8:announce%d:%s4:info%se", len(announce), announce, info),
		hash: hex.EncodeToString(hash[:]),
	}
}

type policyTransport struct {
	client *httpx.Client
	calls  atomic.Int32
}

func (p *policyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p.calls.Add(1)
	if auth := req.URL.User; auth != nil {
		req = req.Clone(req.Context())
		req.SetBasicAuth(auth.Username(), passwordFromURL(auth))
		req.URL.User = nil
	}
	return p.client.Do(req)
}

func passwordFromURL(auth *url.Userinfo) string {
	password, _ := auth.Password()
	return password
}

func policyClient(t *testing.T, policy httpx.Policy) (*http.Client, *policyTransport) {
	t.Helper()
	policy.Purpose = "torrent-client"
	policy.Class = httpx.AdminConfigured
	policy.DisableRetries = true
	c, err := httpx.New(policy)
	if err != nil {
		t.Fatal("build httpx client")
	}
	t.Cleanup(c.CloseIdleConnections)
	transport := &policyTransport{client: c}
	return &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, transport
}

type addFault struct {
	server     *httptest.Server
	dispatched atomic.Int32
	accepted   atomic.Int32
}

func interceptAdd(t *testing.T, endpoint, kind, fault string) *addFault {
	t.Helper()
	u, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal("parse test endpoint")
	}
	f := new(addFault)
	proxy := httputil.NewSingleHostReverseProxy(u)
	proxy.ErrorLog = log.New(io.Discard, "", 0)
	// The incoming path is already the full path used by the client.
	u.Path = ""
	direct := proxy.Director
	proxy.Director = func(req *http.Request) {
		direct(req)
		req.Host = u.Host
		if kind == "qbittorrent" {
			req.Header.Set("Origin", u.Scheme+"://"+u.Host)
		}
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.Request.Header.Get("X-D40-Test-Add") != "1" || (resp.StatusCode != http.StatusOK && (kind != "qbittorrent" || resp.StatusCode != http.StatusAccepted)) {
			return nil
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		// Confirmation from the protocol, plus an independent lookup in the
		// live test. A 409 handshake is never counted as an accepted add.
		if !acceptedAdd(kind, body) {
			resp.Body = io.NopCloser(bytes.NewReader(body))
			return nil
		}
		if f.accepted.Add(1) != 1 { // Forward any replay so it is observable.
			resp.Body = io.NopCloser(bytes.NewReader(body))
			return nil
		}
		switch fault {
		case "disconnect":
			return io.ErrUnexpectedEOF
		case "auth":
			resp.StatusCode = http.StatusForbidden
			if kind == "transmission" {
				resp.StatusCode = http.StatusConflict
				resp.Header.Set("X-Transmission-Session-Id", resp.Request.Header.Get("X-Transmission-Session-Id"))
			}
			resp.Status = fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
			body = nil
			resp.Header.Del("Content-Length")
			resp.ContentLength = 0
			resp.Header.Del("Content-Encoding")
			resp.TransferEncoding = nil
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		conn, _, hijackErr := http.NewResponseController(w).Hijack()
		if hijackErr == nil {
			conn.Close()
		}
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := []byte(nil)
		if r.Body != nil {
			var err error
			body, err = io.ReadAll(r.Body)
			r.Body.Close()
			if err != nil {
				http.Error(w, "unreadable request", 400)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		// A forwarded Accept-Encoding would make the upstream transport pass a
		// compressed response through, hiding the add acknowledgement.
		r.Header.Set("Accept-Encoding", "identity")
		r.Header.Del("X-D40-Test-Add")
		if isAdd(kind, r.URL.Path, body) {
			f.dispatched.Add(1)
			r.Header.Set("X-D40-Test-Add", "1")
		}
		proxy.ServeHTTP(w, r)
	})
	if fault == "transport" {
		f.server = httptest.NewTLSServer(handler)
	} else {
		f.server = httptest.NewServer(handler)
	}
	t.Cleanup(f.server.Close)
	return f
}

func isAdd(kind, path string, body []byte) bool {
	switch kind {
	case "qbittorrent":
		return strings.HasSuffix(path, "/torrents/add")
	case "transmission":
		return bytes.Contains(body, []byte(`"torrent-add"`))
	case "deluge":
		return bytes.Contains(body, []byte(`"core.add_torrent_file"`))
	case "rtorrent":
		return bytes.Contains(body, []byte("<methodName>load.raw"))
	}
	return false
}

func acceptedAdd(kind string, body []byte) bool {
	switch kind {
	case "qbittorrent":
		var reply struct {
			SuccessCount int `json:"success_count"`
			PendingCount int `json:"pending_count"`
		}
		return bytes.Equal(bytes.TrimSpace(body), []byte("Ok.")) ||
			json.Unmarshal(body, &reply) == nil && (reply.SuccessCount == 1 || reply.PendingCount == 1)
	case "transmission":
		var reply struct {
			Result    string                     `json:"result"`
			Arguments map[string]json.RawMessage `json:"arguments"`
		}
		return json.Unmarshal(body, &reply) == nil && reply.Result == "success" && reply.Arguments["torrent-added"] != nil
	case "deluge":
		var reply struct {
			Result string          `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		return json.Unmarshal(body, &reply) == nil && len(reply.Result) == 40 && string(reply.Error) == "null"
	case "rtorrent":
		return bytes.Contains(body, []byte("<params>")) && !bytes.Contains(body, []byte("<fault>"))
	}
	return false
}

type makeHTTPBackend func(string, *http.Client, *log.Logger) (backend, error)

type protocol struct {
	kind, path      string
	native, library makeHTTPBackend
}

func protocols() []protocol {
	return []protocol{
		{"qbittorrent", "", func(s string, _ *http.Client, _ *log.Logger) (backend, error) { return qNative(s) },
			func(s string, h *http.Client, l *log.Logger) (backend, error) { return qLibrary(s, h, l, 5), nil }},
		{"transmission", "/transmission/rpc", func(s string, _ *http.Client, _ *log.Logger) (backend, error) { return tNative(s) },
			func(s string, h *http.Client, _ *log.Logger) (backend, error) { return tLibrary(s, h) }},
		{"deluge", "", func(s string, _ *http.Client, _ *log.Logger) (backend, error) { return dNative(s) }, nil},
		{"rtorrent", "/RPC2", func(s string, _ *http.Client, _ *log.Logger) (backend, error) { return rNative(s) },
			func(s string, h *http.Client, _ *log.Logger) (backend, error) { return rLibrary(s, h), nil }},
	}
}

func requireCall(t *testing.T, name string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s failed (%T)", name, err)
	}
}

func awaitPresent(ctx context.Context, c backend, f fixture, want bool) bool {
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		if present, err := c.present(ctx, f); err == nil && present == want {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

func lifecycle(t *testing.T, c backend, q *qualification) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	f := synthetic(t.Name())
	if c.prepare != nil {
		requireCall(t, "category", c.prepare(ctx))
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.remove(ctx, f)
	})
	requireCall(t, "add", c.add(ctx, f))
	if !awaitPresent(ctx, c, f, true) {
		t.Fatal("added hash and save path were not observed")
	}
	for _, action := range c.actions {
		t.Run(action.name, func(t *testing.T) {
			err := action.run(ctx, f)
			if q != nil && action.name == "observe" {
				switch {
				case errors.Is(err, errEmptyPausedBase):
					q.check(t, emptyBasePath)
				case err == nil:
					q.check(t, "")
				default:
					requireCall(t, action.name, err)
				}
				return
			}
			requireCall(t, action.name, err)
		})
	}
	requireCall(t, "remove", c.remove(ctx, f))
	if !awaitPresent(ctx, c, f, false) {
		t.Fatal("torrent still present after remove")
	}
}

func TestLive(t *testing.T) {
	selected := os.Getenv("D40_CLIENT")
	if selected == "" {
		t.Skip("run ./run-containers.sh to set up an isolated daemon")
	}
	target := os.Getenv("D40_TARGET")
	if (map[string]string{"qbit4": "qbittorrent", "qbit5": "qbittorrent", "transmission": "transmission", "deluge": "deluge", "rtorrent": "rtorrent"})[target] != selected {
		t.Fatal("unknown or mismatched D40_TARGET")
	}
	q := newQualification(t, target)
	for _, p := range protocols() {
		if p.kind != selected {
			continue
		}
		origin := "http://127.0.0.1:" + os.Getenv("D40_PORT")
		endpoint := origin + p.path
		if p.kind == "deluge" {
			connectDelugeWeb(t, origin)
		}
		observer, err := p.native(endpoint, nil, nil)
		requireCall(t, "observer", err)
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		t.Cleanup(cancel)
		var ready bool
		var fallback *backend
		if p.kind == "qbittorrent" {
			h, _ := policyClient(t, httpx.Policy{})
			candidate := qLibrary(endpoint, h, nil, 1)
			fallback = &candidate
		}
		for !ready {
			probeCtx, cancelProbe := context.WithTimeout(ctx, time.Second)
			nativeErr := observer.probe(probeCtx)
			cancelProbe()
			if nativeErr == nil {
				q.check(t, "")
				break
			}
			if fallback != nil {
				probeCtx, cancelProbe := context.WithTimeout(ctx, time.Second)
				fallbackErr := fallback.probe(probeCtx)
				cancelProbe()
				if fallbackErr == nil {
					if !errors.Is(nativeErr, qbittorrent.ErrAuth) || !describeQbitLogin(t, origin) {
						t.Fatal("native probe failed with a different login result")
					}
					q.check(t, auth204)
					observer = *fallback
					ready = true
					continue
				}
			}
			select {
			case <-ctx.Done():
				t.Fatal("daemon probe failed before readiness deadline")
			case <-time.After(250 * time.Millisecond):
			}
		}
		if observer.prepare != nil {
			requireCall(t, "observer setup", observer.prepare(ctx))
		}
		for _, impl := range []struct {
			name string
			make makeHTTPBackend
		}{{"native", p.native}, {"library", p.library}} {
			if impl.make == nil {
				continue
			}
			t.Run(impl.name, func(t *testing.T) {
				h, _ := policyClient(t, httpx.Policy{})
				c, err := impl.make(endpoint, h, nil)
				requireCall(t, "constructor", err)
				t.Run("lifecycle", func(t *testing.T) {
					if !checkLiveProbe(t, q, c.probe(t.Context())) {
						return
					}
					// qBittorrent category is shared with the observer.
					c.prepare = nil
					lifecycle(t, c, q)
				})
				t.Run("lost-add", func(t *testing.T) { liveHTTPFault(t, q, p, impl.make, observer, "disconnect") })
				if p.kind == "qbittorrent" || p.kind == "transmission" {
					t.Run("lost-add-auth-response", func(t *testing.T) { liveHTTPFault(t, q, p, impl.make, observer, "auth") })
				}
			})
		}
		if p.kind == "deluge" {
			liveDelugeLibrary(t, observer)
		}
		t.Run("transport", func(t *testing.T) {
			liveHTTPPolicy(t, p, endpoint)
		})
		if p.kind == "qbittorrent" {
			t.Run("library/one-attempt-auth-response", func(t *testing.T) {
				liveHTTPFault(t, q, p, func(endpoint string, h *http.Client, l *log.Logger) (backend, error) {
					return qLibrary(endpoint, h, l, 1), nil
				}, observer, "auth")
			})
		}
		return
	}
	t.Fatal("unknown D40_CLIENT")
}

func liveHTTPPolicy(t *testing.T, p protocol, upstream string) {
	t.Helper()
	relay := interceptAdd(t, upstream, p.kind, "transport").server
	base := relay.URL + p.path
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	native, err := p.native(base, nil, nil)
	requireCall(t, "native constructor", err)
	if native.probe(ctx) == nil {
		t.Error("native accepted an untrusted relay certificate")
	}
	if p.library == nil {
		return
	}
	pool := x509.NewCertPool()
	pool.AddCert(relay.Certificate())
	address, hits := socksRelay(t, relay.Listener.Addr().String())
	h, transport := policyClient(t, httpx.Policy{
		RootCAs: pool,
		Proxy:   &httpx.Proxy{Kind: "socks5", URL: "socks5://" + address},
	})
	candidate, err := p.library(base, h, nil)
	requireCall(t, "candidate constructor", err)
	requireCall(t, "live daemon probe over trusted TLS and SOCKS5", candidate.probe(ctx))
	if transport.calls.Load() == 0 || hits.Load() == 0 {
		t.Fatal("candidate bypassed the supplied transport")
	}
}

func describeQbitLogin(t *testing.T, origin string) bool {
	t.Helper()
	form := url.Values{"username": {user}, "password": {password}}
	c := &http.Client{Timeout: time.Second}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, origin+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	requireCall(t, "diagnostic request", err)
	req.Header.Set("Origin", origin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.Do(req)
	requireCall(t, "diagnostic login request", err)
	defer resp.Body.Close()
	var sessionCookie bool
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "SID" || strings.HasPrefix(cookie.Name, "QBT_SID_") {
			sessionCookie = true
		}
	}
	t.Logf("qBittorrent login status=%d, session cookie present=%t", resp.StatusCode, sessionCookie)
	return resp.StatusCode == http.StatusNoContent && sessionCookie
}

func checkLiveProbe(t *testing.T, q *qualification, err error) bool {
	t.Helper()
	if errors.Is(err, qbittorrent.ErrAuth) {
		q.check(t, authBlocked)
		return false
	}
	requireCall(t, "probe", err)
	if q.expected[t.Name()] == authBlocked {
		q.check(t, "")
	}
	return true
}

func liveHTTPFault(t *testing.T, q *qualification, p protocol, makeBackend makeHTTPBackend, observer backend, mode string) {
	fault := interceptAdd(t, "http://127.0.0.1:"+os.Getenv("D40_PORT")+p.path, p.kind, mode)
	logs := new(bytes.Buffer)
	h, _ := policyClient(t, httpx.Policy{})
	client, err := makeBackend(fault.server.URL+p.path, h, log.New(logs, "", 0))
	requireCall(t, "constructor", err)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if !checkLiveProbe(t, q, client.probe(ctx)) {
		return
	}
	f := synthetic(t.Name())
	defer func() { _ = observer.remove(ctx, f) }()
	err = client.add(ctx, f)
	dispatched, accepted := fault.dispatched.Load(), fault.accepted.Load()
	present := awaitPresent(ctx, observer, f, true)
	t.Logf("add attempts=%d accepted replies=%d caller returned error=%t hash and path observed=%t", dispatched, accepted, err != nil, present)
	q.check(t, addOutcome(dispatched, accepted, err != nil, present))
}

func response(t *testing.T, kind string, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	switch kind {
	case "qbittorrent":
		switch {
		case strings.HasSuffix(r.URL.Path, "/auth/login"):
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "d40", Path: "/"})
			fmt.Fprint(w, "Ok.")
		case strings.HasSuffix(r.URL.Path, "/app/webapiVersion"):
			fmt.Fprint(w, "2.11.2")
		default:
			fmt.Fprint(w, "Ok.")
		}
	case "transmission":
		var request struct {
			Tag int `json:"tag"`
		}
		decodeJSON(t, r.Body, &request)
		fmt.Fprintf(w, `{"tag":%d,"result":"success","arguments":{"rpc-version":17,"rpc-version-minimum":14,"version":"4.0.6"}}`, request.Tag)
	case "rtorrent":
		fmt.Fprint(w, "<methodResponse><params><param><value><string>0.9.8</string></value></param></params></methodResponse>")
	}
}

func TestHTTPPolicy(t *testing.T) {
	for _, p := range protocols() {
		if p.library == nil {
			continue
		}
		t.Run(p.kind, func(t *testing.T) {
			t.Run("transport-socks-tls", func(t *testing.T) {
				s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { response(t, p.kind, w, r) }))
				defer s.Close()
				pool := x509.NewCertPool()
				pool.AddCert(s.Certificate())
				address, hits := socksRelay(t, s.Listener.Addr().String())
				h, transport := policyClient(t, httpx.Policy{
					RootCAs: pool,
					Proxy:   &httpx.Proxy{Kind: "socks5", URL: "socks5://" + address},
				})
				c, err := p.library(s.URL+p.path, h, nil)
				requireCall(t, "constructor", err)
				requireCall(t, "trusted TLS via SOCKS", c.probe(t.Context()))
				if transport.calls.Load() == 0 || hits.Load() == 0 {
					t.Fatal("injected path was bypassed")
				}
				n, err := p.native(s.URL+p.path, nil, nil)
				requireCall(t, "native constructor", err)
				if n.probe(t.Context()) == nil {
					t.Fatal("native accepted unknown root")
				}
			})
			for _, behavior := range []string{"redirect", "timeout"} {
				t.Run(behavior, func(t *testing.T) {
					var crossed atomic.Int32
					sink := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { crossed.Add(1) }))
					defer sink.Close()
					s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if behavior == "redirect" {
							http.Redirect(w, r, sink.URL, http.StatusTemporaryRedirect)
						} else {
							select {
							case <-r.Context().Done():
							case <-time.After(500 * time.Millisecond):
							}
						}
					}))
					defer s.Close()
					h, _ := policyClient(t, httpx.Policy{Timeout: 80 * time.Millisecond})
					for _, makeBackend := range []makeHTTPBackend{p.native, p.library} {
						c, err := makeBackend(s.URL+p.path, h, nil)
						requireCall(t, "constructor", err)
						ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
						err = c.probe(ctx)
						cancel()
						if err == nil {
							t.Errorf("%s unexpectedly passed", behavior)
						}
					}
					if crossed.Load() != 0 {
						t.Error("redirect escaped configured origin")
					}
				})
			}
		})
	}
}

func TestSyntheticTorrent(t *testing.T) {
	f := synthetic(t.Name())
	got, err := metainfo.Identify(bytes.NewReader(f.data))
	requireCall(t, "synthetic torrent metainfo", err)
	if got.Hash != f.hash || got.Private == nil || !*got.Private {
		t.Fatal("incorrect synthetic metainfo")
	}
}
