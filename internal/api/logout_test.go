package api

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLogout(t *testing.T) {
	var calls atomic.Int32
	var revokedToken atomic.Value
	b := &fakeBackend{}
	b.logout = func(_ context.Context, token string) error {
		calls.Add(1)
		revokedToken.Store(token)
		b.revoked.Store(true)
		return nil
	}
	h := handlerFor(t, b)
	logout := func(mutate func(*http.Request)) *httptest.ResponseRecorder {
		r := request("POST", "/api/v1/auth/logout", "")
		r.Header.Del("Content-Type")
		if mutate != nil {
			mutate(r)
		}
		return serve(h, r)
	}

	// Missing, empty, unknown and duplicated cookies never reach the backend.
	for _, mutate := range map[string]func(*http.Request){
		"missing": func(r *http.Request) { r.Header.Del("Cookie") },
		"empty":   func(r *http.Request) { r.Header.Set("Cookie", sessionCookie+"=") },
		"unknown": func(r *http.Request) { r.Header.Set("Cookie", sessionCookie+"=other") },
		"duplicate": func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session-token"})
		},
		"bearer only": func(r *http.Request) {
			r.Header.Del("Cookie")
			r.Header.Set("Authorization", "Bearer session-token")
		},
	} {
		w := logout(mutate)
		checkProblem(t, w, 401, "unauthenticated")
		checkExpiredCookie(t, w, "/")
	}
	// Cross-origin and header-less unsafe requests are rejected before authentication.
	for _, headers := range []struct{ origin, fetch string }{
		{"", ""}, {"https://evil.example", ""}, {"null", ""}, {"", "cross-site"},
		{testOrigin, "same-site"}, {"http://bonnyread.example", ""},
	} {
		w := logout(func(r *http.Request) {
			r.Header.Del("Origin")
			if headers.origin != "" {
				r.Header.Set("Origin", headers.origin)
			}
			if headers.fetch != "" {
				r.Header.Set("Sec-Fetch-Site", headers.fetch)
			}
		})
		checkProblem(t, w, 403, "csrf_rejected")
		if w.Header().Get("Set-Cookie") != "" {
			t.Fatal("rejected logout set a cookie")
		}
	}
	checkProblem(t, serve(h, request("POST", "/api/v1/auth/logout", `{}`)), 400, "validation_failed")
	if calls.Load() != 0 || b.revoked.Load() {
		t.Fatal("rejected logout reached the backend")
	}

	w := logout(nil)
	if w.Code != 204 || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("logout: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if calls.Load() != 1 || revokedToken.Load() != "session-token" {
		t.Fatalf("backend calls %d", calls.Load())
	}
	checkExpiredCookie(t, w, "/")

	// Replaying the revoked cookie is rejected and changes nothing.
	checkProblem(t, logout(nil), 401, "unauthenticated")
	checkProblem(t, serve(h, request("GET", "/api/v1/items", "")), 401, "unauthenticated")
	if calls.Load() != 1 {
		t.Fatal("replayed logout reached the backend")
	}
}

func TestLogoutCookieScopeAndFailure(t *testing.T) {
	plain, err := New(&fakeBackend{}, "http://127.0.0.1:7979")
	if err != nil {
		t.Fatal(err)
	}
	r := request("POST", "/api/v1/auth/logout", "")
	r.Header.Set("Origin", "http://127.0.0.1:7979")
	w := httptest.NewRecorder()
	AtMount(plain, "/media/bonnyread").ServeHTTP(w, r)
	if w.Code != 204 {
		t.Fatalf("mounted logout: %d %s", w.Code, w.Body)
	}
	checkExpiredCookie(t, w, "/media/bonnyread/")

	b := &fakeBackend{logout: func(context.Context, string) error { return errors.New("private database detail") }}
	w = serve(handlerFor(t, b), request("POST", "/api/v1/auth/logout", ""))
	checkProblem(t, w, 500, "internal_error")
	if w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), "private") {
		t.Fatal("failed logout cleared the cookie or leaked the backend error")
	}
}

func TestLogoutClosesSessionStreams(t *testing.T) {
	b := &fakeBackend{}
	// A long heartbeat proves the stream closes on revocation, not on its session recheck.
	h, err := newHandler(b, testOrigin, 10*time.Millisecond, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{}, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/events" {
			defer func() { done <- struct{}{} }()
		}
		h.ServeHTTP(w, r)
	}))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session-token"})
	resp, err := ts.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if line, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil || line != "retry: 3000\n" {
		t.Fatalf("stream start %q %v", line, err)
	}
	w := serve(h, request("POST", "/api/v1/auth/logout", ""))
	if w.Code != 204 {
		t.Fatalf("logout: %d %s", w.Code, w.Body)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the revoked session's stream stayed open")
	}
}

func checkExpiredCookie(t *testing.T, w *httptest.ResponseRecorder, legacyPath string) {
	t.Helper()
	cookies := w.Result().Cookies()
	if len(cookies) != 2 {
		t.Fatalf("Set-Cookie %q", w.Header().Values("Set-Cookie"))
	}
	c := cookies[0]
	raw := w.Header().Get("Set-Cookie")
	if c.Name != sessionCookie || c.Value != "" || c.MaxAge != -1 || !strings.Contains(raw, "Max-Age=0") ||
		!c.Expires.Before(time.Now()) || c.Path != "/" || c.Domain != "" || !c.HttpOnly ||
		!c.Secure || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("expired cookie attributes %q", raw)
	}
	legacy := cookies[1]
	if legacy.Name != legacySessionCookie || legacy.Value != "" || legacy.MaxAge != -1 || legacy.Path != legacyPath {
		t.Fatalf("legacy expiration attributes %q", legacy)
	}
}
