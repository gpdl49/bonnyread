package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// openSetupApp opens a server with no Owner and no bootstrap owner, and
// starts the setup-URL loop with its output captured.
func openSetupApp(t *testing.T, mutate func(*Config)) (*identityHarness, *bytes.Buffer) {
	t.Helper()
	out := &bytes.Buffer{}
	h := openIdentityApp(t, func(c *Config) {
		c.OwnerName, c.OwnerPasswordFile, c.SetupURLLog = "", "", true
		if mutate != nil {
			mutate(c)
		}
	})
	h.core.setupURLs.out = out
	if err := h.core.startSetupURL(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.core.stopSetupURL)
	return h, out
}

// setupSecret returns the secret of the last printed setup URL.
func setupSecret(t *testing.T, out *bytes.Buffer) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	last := lines[len(lines)-1]
	prefix := identityOrigin + "/setup#t="
	if !strings.HasPrefix(last, prefix) || len(last) != len(prefix)+43 {
		t.Fatal("unexpected setup URL format")
	}
	return strings.TrimPrefix(last, prefix)
}

func setupClaimBody(secret string) string {
	body, _ := json.Marshal(map[string]string{"secret": secret})
	return string(body)
}

func setupCookieOf(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == "bonnyread_setup" {
			if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/api/v1/setup/" || c.Value == "" {
				t.Fatalf("setup cookie attributes %+v", c)
			}
			return c
		}
	}
	t.Fatalf("no setup cookie in %v", w.Result().Header.Values("Set-Cookie"))
	return nil
}

// TestSetupURLCreatesFirstOwner covers API-100 and F2: the printed secret is
// single-use, the setup cookie completes setup once, and both endpoints
// return 404 once an Owner exists (IAM-002).
func TestSetupURLCreatesFirstOwner(t *testing.T) {
	checkPlatformEngines(t, testSetupURLCreatesFirstOwner)
}

func testSetupURLCreatesFirstOwner(t *testing.T, database store.DatabaseConfig) {
	h, out := openSetupApp(t, func(c *Config) { c.Database = database })
	ctx := t.Context()
	secret := setupSecret(t, out)
	meta := decode[struct{ SetupComplete bool }](t, h.send("GET", "/api/v1/meta", "", credential{}))
	if meta.SetupComplete {
		t.Fatal("setup complete before an Owner exists")
	}

	// Users cannot be created without a credential, and completion needs a claim.
	h.expect(h.send("POST", "/api/v1/users", `{"username":"first","password":"fixture testing password","role":"owner"}`, credential{}),
		http.StatusUnauthorized, "unauthenticated")
	h.expect(h.send("POST", "/api/v1/setup/complete", loginBody("first-owner", identityPassword), credential{}),
		http.StatusUnauthorized, "invalid_credentials")
	h.expect(h.send("POST", "/api/v1/setup/claim", setupClaimBody("wrong"), credential{}), http.StatusUnauthorized, "invalid_credentials")
	// Query-string credentials are rejected before routing (IAM-003).
	h.expect(h.send("POST", "/api/v1/setup/claim?token="+secret, setupClaimBody(secret), credential{}), http.StatusBadRequest, "query_credential_rejected")

	w := h.send("POST", "/api/v1/setup/claim", setupClaimBody(secret), credential{})
	h.expect(w, http.StatusNoContent, "")
	claim := setupCookieOf(t, w)
	// The URL secret is single-use.
	h.expect(h.send("POST", "/api/v1/setup/claim", setupClaimBody(secret), credential{}), http.StatusUnauthorized, "invalid_credentials")

	// A weak password keeps the setup cookie so the form can be corrected.
	w = h.send("POST", "/api/v1/setup/complete", loginBody("first-owner", "short"), cookieCredential(claim))
	h.expect(w, http.StatusUnprocessableEntity, "")
	if len(w.Result().Cookies()) != 0 {
		t.Fatalf("validation error changed cookies: %v", w.Result().Header.Values("Set-Cookie"))
	}

	w = h.send("POST", "/api/v1/setup/complete", loginBody("first-owner", identityPassword), cookieCredential(claim))
	h.expect(w, http.StatusOK, "")
	if body := decode[struct{ TotpEnrolmentRequired bool }](t, w); body.TotpEnrolmentRequired {
		t.Fatal("loopback-only setup required TOTP enrolment")
	}
	var session *http.Cookie
	cleared := false
	for _, c := range w.Result().Cookies() {
		switch c.Name {
		case "__Host-br_session":
			session = c
		case "bonnyread_setup":
			cleared = c.MaxAge < 0
		}
	}
	if session == nil || !cleared {
		t.Fatal("completion did not issue a session and clear the setup cookie")
	}
	owner, err := h.core.store.Catalog.User.Query().Only(ctx)
	if err != nil || owner.Username != "first-owner" || owner.Role != user.RoleOwner || owner.Kind != user.KindHuman {
		t.Fatalf("owner %+v %v", owner, err)
	}
	h.expect(h.send("GET", "/api/v1/users", "", cookieCredential(session)), http.StatusOK, "")
	logins := h.audit("auth.login")
	if len(logins) != 1 || logins[0].Diff["method"] != "setup_url" || logins[0].Outcome != auditevent.OutcomeOk {
		t.Fatalf("login audit %+v", logins)
	}
	if created := h.audit("user.created"); len(created) != 1 || created[0].ActorSystem != "bootstrap" {
		t.Fatalf("user.created audit %+v", created)
	}

	// Once an Owner exists both endpoints are 404 and no URL is printed.
	h.expect(h.send("POST", "/api/v1/setup/complete", loginBody("second-owner", identityPassword), cookieCredential(claim)),
		http.StatusNotFound, "not_found")
	h.expect(h.send("POST", "/api/v1/setup/claim", setupClaimBody(secret), credential{}), http.StatusNotFound, "not_found")
	if _, err := h.core.SetupURL(ctx); err == nil {
		t.Fatal("setup-url after an Owner exists")
	}
	if done, err := h.core.replaceSetupURL(ctx); err != nil || !done {
		t.Fatalf("replace loop continues after setup: done=%t err=%v", done, err)
	}
	if left, err := h.core.store.Catalog.PairingSecret.Query().Count(ctx); err != nil || left != 1 {
		t.Fatalf("pairing secrets after setup: %d %v", left, err)
	}
	h.reopen()
	h.core.setupURLs.out = out
	before := out.Len()
	if err := h.core.startSetupURL(ctx); err != nil || out.Len() != before {
		t.Fatalf("restart printed a setup URL: %v", err)
	}
}

// TestSetupURLExpiryAndReplacement covers the replacement of an expired
// secret, the 10-minute claim window, and the CLI path.
func TestSetupURLExpiryAndReplacement(t *testing.T) {
	h, out := openSetupApp(t, nil)
	ctx := t.Context()
	first := setupSecret(t, out)
	// A live secret is not replaced.
	if _, err := h.core.replaceSetupURL(ctx); err != nil || setupSecret(t, out) != first || bytes.Count(out.Bytes(), []byte("\n")) != 1 {
		t.Fatalf("live secret replaced: %v", err)
	}
	h.advance(bootstrapSecretLifetime)
	h.expect(h.send("POST", "/api/v1/setup/claim", setupClaimBody(first), credential{}), http.StatusUnauthorized, "invalid_credentials")
	if _, err := h.core.replaceSetupURL(ctx); err != nil {
		t.Fatal(err)
	}
	second := setupSecret(t, out)
	if second == first || bytes.Count(out.Bytes(), []byte("\n")) != 2 {
		t.Fatal("expected one operator line per issued startup secret")
	}
	// A claim expires after 10 minutes.
	w := h.send("POST", "/api/v1/setup/claim", setupClaimBody(second), credential{})
	h.expect(w, http.StatusNoContent, "")
	claim := setupCookieOf(t, w)
	h.advance(setupClaimLifetime)
	h.expect(h.send("POST", "/api/v1/setup/complete", loginBody("late-owner", identityPassword), cookieCredential(claim)),
		http.StatusUnauthorized, "invalid_credentials")

	// `bonnyread setup-url` mints a fresh URL on demand; older ones stay valid.
	cli, err := h.core.SetupURL(ctx)
	if err != nil || !strings.HasPrefix(cli, identityOrigin+"/setup#t=") {
		t.Fatal("setup-url did not return a fresh setup URL")
	}
	third := strings.TrimPrefix(cli, identityOrigin+"/setup#t=")
	h.expect(h.send("POST", "/api/v1/setup/claim", setupClaimBody(third), credential{}), http.StatusNoContent, "")
}

// TestSetupURLThrottlesClaims applies the IAM-058 IP limit to setup claims.
func TestSetupURLThrottlesClaims(t *testing.T) {
	h, out := openSetupApp(t, nil)
	secret := setupSecret(t, out)
	for range 30 {
		h.expect(h.send("POST", "/api/v1/setup/claim", setupClaimBody("guess"), credential{}), http.StatusUnauthorized, "invalid_credentials")
	}
	w := h.send("POST", "/api/v1/setup/claim", setupClaimBody(secret), credential{})
	h.expect(w, http.StatusTooManyRequests, "login_throttled")
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("throttled claim without Retry-After")
	}
	if denied := h.audit("pairing.claimed"); len(denied) != 30 || denied[0].Outcome != auditevent.OutcomeDenied {
		t.Fatalf("denied claims audited %d", len(denied))
	}
}

// TestSetupURLRequiresTOTPOffLoopback: an Owner created through the setup URL
// on a non-loopback server must enrol TOTP before anything else (IAM-024).
func TestSetupURLRequiresTOTPOffLoopback(t *testing.T) {
	h, out := openSetupApp(t, func(c *Config) { c.ListenAddress = "0.0.0.0:7979" })
	w := h.send("POST", "/api/v1/setup/claim", setupClaimBody(setupSecret(t, out)), credential{})
	h.expect(w, http.StatusNoContent, "")
	w = h.send("POST", "/api/v1/setup/complete", loginBody("remote-owner", identityPassword), cookieCredential(setupCookieOf(t, w)))
	h.expect(w, http.StatusOK, "")
	if body := decode[struct{ TotpEnrolmentRequired bool }](t, w); !body.TotpEnrolmentRequired {
		t.Fatal("non-loopback setup did not require TOTP")
	}
	var session *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "__Host-br_session" {
			session = c
		}
	}
	h.expect(h.send("GET", "/api/v1/users", "", cookieCredential(session)), http.StatusForbidden, "totp_enrolment_required")
}

// TestSetupURLDisabledByBootstrapOwner: with BOOTSTRAP_OWNER_* set no setup
// secret exists and the endpoints are 404 (API-101).
func TestSetupURLDisabledByBootstrapOwner(t *testing.T) {
	h := openIdentityApp(t, func(c *Config) { c.SetupURLLog = true })
	out := &bytes.Buffer{}
	h.core.setupURLs.out = out
	if err := h.core.startSetupURL(t.Context()); err != nil || out.Len() != 0 {
		t.Fatalf("bootstrap owner setup startup: error=%v, output bytes=%d", err, out.Len())
	}
	h.expect(h.send("POST", "/api/v1/setup/claim", setupClaimBody("anything"), credential{}), http.StatusNotFound, "not_found")
	if _, err := h.core.SetupURL(t.Context()); err == nil {
		t.Fatal("SetupURL with a bootstrap owner")
	}
	if n, err := h.core.store.Catalog.PairingSecret.Query().Count(t.Context()); err != nil || n != 0 {
		t.Fatalf("pairing secrets %d %v", n, err)
	}
}

// TestSetupURLWithoutLogging creates the secret but prints nothing; the CLI
// path still works (desktop installs, BONNYREAD_SETUP_URL_LOG=false).
func TestSetupURLWithoutLogging(t *testing.T) {
	h, out := openSetupApp(t, func(c *Config) { c.SetupURLLog = false })
	if out.Len() != 0 {
		t.Fatal("printed a setup URL with BONNYREAD_SETUP_URL_LOG=false")
	}
	cli, err := h.core.SetupURL(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	secret := strings.TrimPrefix(cli, identityOrigin+"/setup#t=")
	h.expect(h.send("POST", "/api/v1/setup/claim", setupClaimBody(secret), credential{}), http.StatusNoContent, "")
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("the handle is invalid") }

// A Windows service has no valid stdout: printing the setup URL there must
// not stop the core, and the secret it created stays claimable via setup-url.
func TestSetupURLPrintFailureIsNotFatal(t *testing.T) {
	h := openIdentityApp(t, func(c *Config) {
		c.OwnerName, c.OwnerPasswordFile, c.SetupURLLog = "", "", true
	})
	h.core.setupURLs.out = failingWriter{}
	if err := h.core.startSetupURL(t.Context()); err != nil {
		t.Fatalf("startSetupURL with a broken stdout: %v", err)
	}
	t.Cleanup(h.core.stopSetupURL)
}
