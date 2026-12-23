package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent/user"
)

func TestFirstOwnerRequiresBootstrapConfiguration(t *testing.T) {
	ctx := t.Context()
	config := identityConfig(t)
	for _, tc := range []struct{ name, username, file, want string }{
		{"neither", "", "", "initial Owner requires BOOTSTRAP_OWNER_USERNAME and BOOTSTRAP_OWNER_PASSWORD_FILE"},
		{"username only", config.OwnerName, "", "initial Owner requires BOOTSTRAP_OWNER_USERNAME and BOOTSTRAP_OWNER_PASSWORD_FILE"},
		{"password file only", "", config.OwnerPasswordFile, "initial Owner requires BOOTSTRAP_OWNER_USERNAME and BOOTSTRAP_OWNER_PASSWORD_FILE"},
		{"missing file", config.OwnerName, config.OwnerPasswordFile + ".missing", "could not read initial Owner password file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			incomplete := config
			incomplete.OwnerName, incomplete.OwnerPasswordFile = tc.username, tc.file
			core, err := Open(t.Context(), incomplete)
			if core != nil {
				_ = core.Close()
			}
			if core != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Open returned app=%t, error=%v, want %q", core != nil, err, tc.want)
			}

			db, err := store.Open(t.Context(), config.StateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			hasUser, err := db.Catalog.User.Query().Exist(t.Context())
			if err != nil || hasUser {
				t.Fatalf("failed bootstrap left a user: exists=%t, err=%v", hasUser, err)
			}
			hasServer, err := db.Catalog.Server.Query().Exist(t.Context())
			if err != nil || hasServer {
				t.Fatalf("failed bootstrap left a server identity: exists=%t, err=%v", hasServer, err)
			}
		})
	}

	h := &identityHarness{t: t, clock: time.Unix(1_900_000_000, 0), config: config}
	h.open()
	t.Cleanup(func() { _ = h.core.Close() })
	h.expect(h.send("POST", "/api/v1/users", `{"username":"uninvited-owner","password":"fixture testing password","role":"owner"}`, credential{}),
		http.StatusUnauthorized, "unauthenticated")
	owner, err := h.core.store.Catalog.User.Query().Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if owner.Username != config.OwnerName || owner.Kind != user.KindHuman || owner.Role != user.RoleOwner {
		t.Fatalf("bootstrap created %q (%s, %s), want human Owner %q", owner.Username, owner.Kind, owner.Role, config.OwnerName)
	}
	h.expect(h.send("GET", "/api/v1/users", "", cookieCredential(h.login())), http.StatusOK, "")

	// Restart with a different bootstrap username and the same valid password
	// file. Startup must retain the existing Owner and must not create another.
	h.config.OwnerName = "replacement-owner"
	h.reopen()
	retained, err := h.core.store.Catalog.User.Query().Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if retained.ID != owner.ID || retained.Username != owner.Username || retained.Role != user.RoleOwner {
		t.Fatalf("restart changed the bootstrapped Owner to %q (%s)", retained.Username, retained.Role)
	}
	h.expect(h.send("POST", "/api/v1/auth/login", loginBody(h.config.OwnerName, identityPassword), credential{}),
		http.StatusUnauthorized, "invalid_credentials")
	h.expect(h.send("GET", "/api/v1/users", "", cookieCredential(h.login())), http.StatusOK, "")
}

func TestAuthorizationAcrossHTTPEntryPoints(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := h.login()
	h.addUser("fixture-viewer", user.RoleViewer)
	viewer := h.loginAs("fixture-viewer")
	createKey := func(body string) string {
		t.Helper()
		w := h.send("POST", "/api/v1/api-keys", body, cookieCredential(owner))
		h.expect(w, http.StatusCreated, "")
		return decode[struct{ Secret string }](t, w).Secret
	}
	libraryKey := createKey(`{"name":"library reader","permissions":["library:read"]}`)
	metricsKey := createKey(`{"name":"metrics reader","permissions":["metrics:read"]}`)

	for _, route := range []struct {
		path, contentType              string
		viewer, libraryKey, metricsKey bool
	}{
		{"/api/v1/items", "application/json", true, true, false},
		{"/api/v1/events", "text/event-stream", true, true, false},
		{"/metrics", "text/plain", false, false, true},
		{"/metrics/cluster", "text/plain", false, false, true},
		{"/api/v1/openapi.json", "application/json", true, true, true},
	} {
		t.Run(route.path, func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				cred   credential
				status int
			}{
				{"anonymous", credential{}, http.StatusUnauthorized},
				{"owner session", cookieCredential(owner), http.StatusOK},
				{"viewer session", cookieCredential(viewer), permissionStatus(route.viewer)},
				{"library bearer", keyCredential("Authorization", "Bearer "+libraryKey), permissionStatus(route.libraryKey)},
				{"library key header", keyCredential("X-Api-Key", libraryKey), permissionStatus(route.libraryKey)},
				{"metrics bearer", keyCredential("Authorization", "Bearer "+metricsKey), permissionStatus(route.metricsKey)},
				{"metrics key header", keyCredential("X-Api-Key", metricsKey), permissionStatus(route.metricsKey)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					r := h.request("GET", route.path, "", tc.cred)
					ctx, cancel := context.WithCancel(r.Context())
					defer cancel()
					w := &cancelOnFlush{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
					h.handler.ServeHTTP(w, r.WithContext(ctx))
					switch tc.status {
					case http.StatusUnauthorized:
						h.expect(w.ResponseRecorder, http.StatusUnauthorized, "unauthenticated")
					case http.StatusForbidden:
						h.expect(w.ResponseRecorder, http.StatusForbidden, "forbidden")
					}
					if tc.status != http.StatusOK {
						return
					}
					h.expect(w.ResponseRecorder, http.StatusOK, "")
					if got := w.Header().Get("Content-Type"); !strings.HasPrefix(got, route.contentType) {
						t.Fatalf("Content-Type %q, want %q", got, route.contentType)
					}
					if route.path == "/api/v1/events" && (!w.Flushed || !strings.HasPrefix(w.Body.String(), "retry: ")) {
						t.Fatalf("SSE did not open: %q", w.Body)
					}
				})
			}
		})
	}
}

func permissionStatus(allowed bool) int {
	if allowed {
		return http.StatusOK
	}
	return http.StatusForbidden
}

// Stop the SSE handler after the opening frame without a listener or a timer.
type cancelOnFlush struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w *cancelOnFlush) Flush() {
	w.ResponseRecorder.Flush()
	w.cancel()
}
