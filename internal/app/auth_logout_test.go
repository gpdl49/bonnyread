package app

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/session"
)

func TestLogoutRevokesOnlyItsSession(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	ctx := t.Context()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"downloads", "library"} {
		if err := os.Mkdir(filepath.Join(base, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	const password = "fixture testing password"
	if err := os.WriteFile(filepath.Join(base, "owner"), []byte(password), 0600); err != nil {
		t.Fatal(err)
	}
	core, err := Open(ctx, Config{
		StateDir: filepath.Join(base, "state"), DownloadDir: filepath.Join(base, "downloads"),
		LibraryDir: filepath.Join(base, "library"), IndexerOrigin: "http://127.0.0.1:1", IndexerKey: "fixture-key",
		NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader-key",
		OwnerName: "fixture-owner", OwnerPasswordFile: filepath.Join(base, "owner"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.Close() })
	const origin = "https://bonnyread.example"
	handler, err := httpapi.New(core, origin)
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, route, body string, cookie *http.Cookie, requestOrigin string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/"+route, strings.NewReader(body))
		if requestOrigin != "" {
			r.Header.Set("Origin", requestOrigin)
		}
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	login := func() *http.Cookie {
		t.Helper()
		w := send("POST", "auth/login", `{"username":"fixture-owner","password":"`+password+`"}`, nil, origin)
		if w.Code != 204 || len(w.Result().Cookies()) != 1 {
			t.Fatalf("login: %d %s", w.Code, w.Body)
		}
		return w.Result().Cookies()[0]
	}
	expectStatus := func(w *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if w.Code != status || (code != "" && !strings.Contains(w.Body.String(), `"code":"`+code+`"`)) {
			t.Fatalf("got %d %s, want %d %s", w.Code, w.Body, status, code)
		}
	}
	sessions := func() int {
		t.Helper()
		n, err := core.store.Catalog.Session.Query().Count(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	first, second := login(), login()
	if first.Value == second.Value || sessions() != 2 {
		t.Fatalf("expected two distinct sessions, have %d", sessions())
	}
	expectStatus(send("GET", "items", "", first, ""), 200, "")

	// Missing and invalid cookies are rejected without touching stored sessions.
	expectStatus(send("POST", "auth/logout", "", nil, origin), 401, "unauthenticated")
	expectStatus(send("POST", "auth/logout", "", &http.Cookie{Name: first.Name, Value: strings.Repeat("A", 43)}, origin), 401, "unauthenticated")
	expectStatus(send("POST", "auth/logout", "", &http.Cookie{Name: first.Name, Value: "short"}, origin), 401, "unauthenticated")
	// A cross-origin request, or one without Origin or Sec-Fetch-Site, cannot end a session.
	for _, requestOrigin := range []string{"https://evil.example", ""} {
		expectStatus(send("POST", "auth/logout", "", first, requestOrigin), 403, "csrf_rejected")
	}
	if sessions() != 2 {
		t.Fatal("a rejected logout revoked a session")
	}

	w := send("POST", "auth/logout", "", first, origin)
	expectStatus(w, 204, "")
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != first.Name || cookies[0].Value != "" || cookies[0].MaxAge != -1 ||
		cookies[0].Path != first.Path || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("logout cookie %q", w.Header().Values("Set-Cookie"))
	}
	if exists, err := core.store.Catalog.Session.Query().Where(session.IDEQ(identity.TokenHash(first.Value))).Exist(ctx); err != nil || exists {
		t.Fatalf("revoked session row remains: %t %v", exists, err)
	}
	if sessions() != 1 {
		t.Fatalf("logout removed %d sessions", 2-sessions())
	}

	// The old cookie no longer works anywhere, and a repeated logout changes nothing.
	expectStatus(send("GET", "items", "", first, ""), 401, "unauthenticated")
	expectStatus(send("GET", "events", "", first, ""), 401, "unauthenticated")
	expectStatus(send("POST", "auth/logout", "", first, origin), 401, "unauthenticated")
	if principal, err := core.Authenticate(ctx, access.CredentialSession, first.Value); err != nil || principal.Authenticated() {
		t.Fatalf("revoked cookie authenticated: %+v %v", principal, err)
	}
	if err := core.Logout(ctx, first.Value); err != nil {
		t.Fatalf("repeated backend logout: %v", err)
	}

	// The Owner's other session is unaffected.
	expectStatus(send("GET", "items", "", second, ""), 200, "")
	if sessions() != 1 {
		t.Fatal("repeated logout changed stored sessions")
	}

	// Logout publishes nothing: no events, and no cookie or password in logs.
	if _, newest, err := core.EventBounds(ctx); err != nil || newest != 0 {
		t.Fatalf("logout published events up to %d (%v)", newest, err)
	}
	for _, secret := range []string{first.Value, second.Value, identity.TokenHash(first.Value), password} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("logs contain a session secret or the Owner password")
		}
	}
	if !strings.Contains(logs.String(), "HTTP API request") {
		t.Fatal("log capture did not observe the API")
	}
}
