package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
)

func TestSessionCookieTransport(t *testing.T) {
	for _, tc := range []struct {
		name, origin, peer, forwarded, cookie string
		tls                                   bool
	}{
		{name: "HTTPS origin", origin: testOrigin, cookie: sessionCookie},
		{name: "trusted ingress", origin: testOrigin, peer: "10.0.0.5:40000", forwarded: "https", cookie: sessionCookie},
		{name: "loopback IPv4", origin: "http://127.0.0.1:7979", cookie: sessionCookie},
		{name: "loopback IPv6", origin: "http://[::1]:7979", cookie: sessionCookie},
		{name: "localhost", origin: "http://localhost:7979", cookie: sessionCookie},
		{name: "LAN HTTP", origin: "http://192.168.1.10:7979", cookie: plainSessionCookie},
		{name: "forged forwarded upgrade", origin: "http://192.168.1.10:7979", peer: "192.168.1.90:40000", forwarded: "https", cookie: plainSessionCookie},
		{name: "forged forwarded downgrade", origin: testOrigin, peer: "192.168.1.90:40000", forwarded: "http", cookie: sessionCookie},
		{name: "direct TLS", origin: "http://192.168.1.10:7979", tls: true, cookie: sessionCookie},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := newForwardBackend(false)
			backend.login = func(context.Context, string, string) (identity.LoginSession, error) {
				return identity.LoginSession{Token: "session-token", ExpiresAt: time.Now().Add(time.Hour)}, nil
			}
			backend.execute = func(_ context.Context, call Call) (Reply, error) {
				if call.Operation == "getMeta" {
					return Reply{Status: http.StatusOK, Body: json.RawMessage(`{"setupComplete":true}`)}, nil
				}
				return Reply{Status: http.StatusOK, Body: json.RawMessage(`{"items":[]}`)}, nil
			}
			handler, err := New(backend, tc.origin)
			if err != nil {
				t.Fatal(err)
			}
			const mount = "/test/bonnyread"
			send := func(method, path, body, name string) *httptest.ResponseRecorder {
				r := request(method, path, body)
				r.Header.Del("Cookie")
				r.Header.Set("Origin", tc.origin)
				if tc.peer != "" {
					r.RemoteAddr = tc.peer
				}
				if tc.forwarded != "" {
					r.Header.Set("X-Forwarded-Proto", tc.forwarded)
					r.Header.Set("Forwarded", "proto="+tc.forwarded)
				}
				if tc.tls {
					r.TLS = &tls.ConnectionState{}
				}
				if name != "" {
					r.AddCookie(&http.Cookie{Name: name, Value: "session-token"})
				}
				return serve(AtMount(handler, mount), r)
			}
			secure := tc.cookie == sessionCookie
			meta := send("GET", "/api/v1/meta", "", "")
			var info struct{ InsecureSessionCookie bool }
			if err := json.Unmarshal(meta.Body.Bytes(), &info); meta.Code != 200 || err != nil || info.InsecureSessionCookie == secure {
				t.Fatalf("metadata: %d %s", meta.Code, meta.Body)
			}

			w := send("POST", "/api/v1/auth/login", `{"username":"owner","password":"fixture-password"}`, legacySessionCookie)
			cookies := w.Result().Cookies()
			if w.Code != 204 || len(cookies) != 2 {
				t.Fatalf("login: status %d, cookies %d", w.Code, len(cookies))
			}
			if c := cookies[0]; c.Name != tc.cookie || c.Value != "session-token" || c.Secure != secure ||
				c.Path != "/" || c.Domain != "" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
				t.Fatal("incorrect session cookie attributes")
			}
			if c := cookies[1]; c.Name != legacySessionCookie || c.Value != "" || c.MaxAge != -1 || c.Path != mount+"/" {
				t.Fatal("legacy cookie was not expired at its original mount path")
			}
			for _, name := range []string{sessionCookie, plainSessionCookie, legacySessionCookie} {
				w := send("GET", "/api/v1/items", "", name)
				if name == tc.cookie {
					if w.Code != 200 {
						t.Fatalf("current cookie refused: %d %s", w.Code, w.Body)
					}
				} else {
					checkProblem(t, w, 401, "unauthenticated")
				}
			}
			w = send("POST", "/api/v1/auth/logout", "", tc.cookie)
			cookies = w.Result().Cookies()
			if w.Code != 204 || len(cookies) != 2 || cookies[0].Name != tc.cookie || cookies[0].MaxAge != -1 ||
				cookies[0].Path != "/" || cookies[0].Secure != secure || cookies[1].Name != legacySessionCookie ||
				cookies[1].MaxAge != -1 || cookies[1].Path != mount+"/" {
				t.Fatalf("logout: status %d, cookies %d", w.Code, len(cookies))
			}
			checkProblem(t, send("GET", "/api/v1/items", "", tc.cookie), 401, "unauthenticated")
		})
	}
}
