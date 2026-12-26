package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// Security invariants of roadmap E1.7 for the sign-in, setup and pairing
// entry points (IAM-001, IAM-002, IAM-003, IAM-007, IAM-009, API-006).
// TestFirstLiveAuthenticationContract pins the public operation list; these
// tests check behaviour at each new entry point.

// pairingBackend records setup and pairing calls on top of fakeBackend.
type pairingBackend struct {
	fakeBackend
	calls []string
}

func (b *pairingBackend) ClaimSetup(_ context.Context, secret string) (string, time.Time, error) {
	b.calls = append(b.calls, "claimSetup:"+secret)
	if secret != "bootstrap-secret" {
		return "", time.Time{}, &Problem{Status: 401, Code: "invalid_credentials", Detail: "invalid"}
	}
	return "setup-token", time.Now().Add(10 * time.Minute), nil
}

func (b *pairingBackend) CompleteSetup(_ context.Context, token, username, _ string) (LoginSession, error) {
	b.calls = append(b.calls, "completeSetup:"+token+":"+username)
	if token != "setup-token" {
		return LoginSession{}, &Problem{Status: 401, Code: "invalid_credentials", Detail: "invalid"}
	}
	return LoginSession{Token: "session-token", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (b *pairingBackend) CreatePairingSecret(ctx context.Context, _ gen.PairingSecretInput) (gen.PairingSecret, error) {
	b.calls = append(b.calls, "createPairingSecret:"+RequestMetaFrom(ctx).Principal.UserID)
	return gen.PairingSecret{Secret: "s", Code: "ABCD-EFGH-JK", Link: "bonnyread://pair", ExpiresAt: time.Now()}, nil
}

func (b *pairingBackend) ClaimPairing(_ context.Context, input gen.PairingClaim) (string, error) {
	b.calls = append(b.calls, "claimPairing:"+input.Device.Name)
	return "brd_device", nil
}

var newEntryPoints = []struct{ path, body string }{
	{"/api/v1/setup/claim", `{"secret":"bootstrap-secret"}`},
	{"/api/v1/setup/complete", `{"username":"owner","password":"fixture testing password"}`},
	{"/api/v1/pairing/claim", `{"secret":"pairing-secret","device":{"name":"laptop"}}`},
	{"/api/v1/pairing/secrets", `{}`},
	{"/api/v1/auth/native/exchange", `{"code":"c","codeVerifier":"vvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvv","device":{"name":"laptop"}}`},
}

func TestNewEntryPointsRejectQueryCredentials(t *testing.T) {
	b := &pairingBackend{}
	h := handlerFor(t, b)
	for _, entry := range newEntryPoints {
		for _, query := range []string{"token=fixture-secret", "access_token=fixture-secret", "x=brd_fixture-secret", "bonnyread_setup=fixture-secret"} {
			w := serve(h, request("POST", entry.path+"?"+query, entry.body))
			checkProblem(t, w, 400, "query_credential_rejected")
			if strings.Contains(w.Body.String(), "fixture-secret") {
				t.Fatal("response included a query credential")
			}
		}
	}
	if len(b.calls) != 0 {
		t.Fatalf("backend reached with a query credential: %v", b.calls)
	}
}

func TestNewEntryPointsRequireSameOrigin(t *testing.T) {
	b := &pairingBackend{}
	h := handlerFor(t, b)
	for _, entry := range newEntryPoints {
		r := request("POST", entry.path, entry.body)
		r.Header.Set("Origin", "https://other.example")
		checkProblem(t, serve(h, r), 403, "csrf_rejected")
	}
	if len(b.calls) != 0 {
		t.Fatalf("backend reached cross-origin: %v", b.calls)
	}
}

// TestPairingSecretsHaveNoUnauthenticatedMode: creating a pairing secret
// needs a session; forged forward-auth headers and forwarding headers from
// loopback do not authenticate (IAM-001, IAM-045), and bearer credentials
// are refused by x-session-only.
func TestPairingSecretsHaveNoUnauthenticatedMode(t *testing.T) {
	b := &pairingBackend{}
	h := handlerFor(t, b)
	for _, peer := range []string{"127.0.0.1:50000", "[::1]:50000"} {
		r := request("POST", "/api/v1/pairing/secrets", `{}`)
		r.Header.Del("Cookie")
		r.RemoteAddr = peer
		r.Header.Set("Remote-User", "owner")
		r.Header.Set("Remote-Groups", "owners")
		r.Header.Set("X-Forwarded-For", "127.0.0.1")
		checkProblem(t, serve(h, r), 401, "unauthenticated")
	}
	r := request("POST", "/api/v1/pairing/secrets", `{}`)
	r.Header.Del("Cookie")
	r.Header.Set("Authorization", "Bearer brd_device")
	checkProblem(t, serve(h, r), 401, "unauthenticated")
	if len(b.calls) != 0 {
		t.Fatalf("backend reached without a session: %v", b.calls)
	}
	w := serve(h, request("POST", "/api/v1/pairing/secrets", `{}`))
	if w.Code != 201 || len(b.calls) != 1 || b.calls[0] != "createPairingSecret:owner" {
		t.Fatalf("session create: %d %v", w.Code, b.calls)
	}
}

// TestSetupFlowCookies: the setup cookie is HttpOnly, strict and scoped to the
// setup operations, completion requires it, and completion clears it.
func TestSetupFlowCookies(t *testing.T) {
	b := &pairingBackend{}
	h := handlerFor(t, b)
	r := request("POST", "/api/v1/setup/claim", `{"secret":"bootstrap-secret"}`)
	r.Header.Del("Cookie")
	w := serve(h, r)
	cookies := w.Result().Cookies()
	if w.Code != 204 || len(cookies) != 1 || cookies[0].Name != setupCookie || !cookies[0].HttpOnly || !cookies[0].Secure ||
		cookies[0].Path != "/api/v1/setup/" || cookies[0].Value != "setup-token" {
		t.Fatalf("claim: %d %v", w.Code, w.Header().Values("Set-Cookie"))
	}
	r = request("POST", "/api/v1/setup/complete", `{"username":"owner","password":"fixture testing password"}`)
	r.Header.Del("Cookie")
	checkProblem(t, serve(h, r), 401, "invalid_credentials")

	r = request("POST", "/api/v1/setup/complete", `{"username":"owner","password":"fixture testing password"}`)
	r.Header.Del("Cookie")
	r.AddCookie(cookies[0])
	w = serve(h, r)
	var session, cleared bool
	for _, c := range w.Result().Cookies() {
		session = session || (c.Name == sessionCookie && c.Value == "session-token")
		cleared = cleared || (c.Name == setupCookie && c.MaxAge < 0)
	}
	if w.Code != 200 || !session || !cleared {
		t.Fatalf("complete: %d %v", w.Code, w.Header().Values("Set-Cookie"))
	}
}

// TestSetupUnavailableWithoutBackend: a backend that does not implement
// setup reports 404, never an open setup (IAM-002).
func TestSetupUnavailableWithoutBackend(t *testing.T) {
	h := handlerFor(t, &fakeBackend{})
	r := request("POST", "/api/v1/setup/claim", `{"secret":"bootstrap-secret"}`)
	r.Header.Del("Cookie")
	checkProblem(t, serve(h, r), 404, "not_found")
}

// oidcBackend records OIDC calls on top of fakeBackend.
type oidcBackend struct {
	fakeBackend
	calls []string
	err   error
}

func (b *oidcBackend) StartOIDC(_ context.Context, slug string) (OIDCStart, error) {
	b.calls = append(b.calls, "start:"+slug)
	return OIDCStart{URL: "https://idp.example/authorize?state=s", Cookie: "signed-state", Expires: time.Now().Add(10 * time.Minute)}, nil
}

func (b *oidcBackend) CompleteOIDC(_ context.Context, slug, cookie string, params gen.CompleteOidcSignInParams) (LoginSession, error) {
	b.calls = append(b.calls, "complete:"+slug+":"+cookie)
	if b.err != nil {
		return LoginSession{}, b.err
	}
	if cookie != "signed-state" || params.Code == nil {
		return LoginSession{}, &Problem{Status: 401, Code: "invalid_credentials", Detail: "invalid"}
	}
	return LoginSession{Token: "session-token", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (b *oidcBackend) ListOIDCProviders(ctx context.Context) (gen.OidcProviders, error) {
	b.calls = append(b.calls, "list:"+RequestMetaFrom(ctx).Principal.UserID)
	return gen.OidcProviders{Items: []gen.OidcProvider{}}, nil
}

func (b *oidcBackend) CreateOIDCProvider(context.Context, gen.OidcProviderInput) (gen.OidcProvider, error) {
	b.calls = append(b.calls, "create")
	return gen.OidcProvider{}, nil
}

func (b *oidcBackend) ReplaceOIDCProvider(context.Context, string, gen.OidcProviderInput) (gen.OidcProvider, error) {
	b.calls = append(b.calls, "replace")
	return gen.OidcProvider{}, nil
}

func (b *oidcBackend) DeleteOIDCProvider(context.Context, string) error {
	b.calls = append(b.calls, "delete")
	return nil
}

func oidcRequest(path string, cookie string) *http.Request {
	r := request("GET", path, "")
	r.Header.Del("Cookie")
	r.Header.Del("Origin")
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: oidcCookie, Value: cookie})
	}
	return r
}

// TestOIDCEntryPointsRejectQueryCredentials: the public OIDC redirects take
// no credential from the query string, including the state cookie's name.
func TestOIDCEntryPointsRejectQueryCredentials(t *testing.T) {
	b := &oidcBackend{}
	h := handlerFor(t, b)
	for _, path := range []string{"/api/v1/auth/oidc/corp/start", "/api/v1/auth/oidc/corp/callback"} {
		for _, query := range []string{"token=fixture-secret", "access_token=fixture-secret", "code=brd_fixture-secret", "bonnyread_oidc=fixture-secret", "bonnyread_session=fixture-secret"} {
			w := serve(h, oidcRequest(path+"?"+query, "signed-state"))
			checkProblem(t, w, 400, "query_credential_rejected")
			if strings.Contains(w.Body.String(), "fixture-secret") {
				t.Fatal("response included a query credential")
			}
		}
	}
	if len(b.calls) != 0 {
		t.Fatalf("backend reached with a query credential: %v", b.calls)
	}
}

// TestOIDCCallbackCookies: start sets a Lax, HttpOnly state cookie scoped to
// the OIDC operations; the callback hands only that cookie to the backend,
// always clears it, and redirects to the UI with a session or an error code.
func TestOIDCCallbackCookies(t *testing.T) {
	b := &oidcBackend{}
	h := handlerFor(t, b)
	w := serve(h, oidcRequest("/api/v1/auth/oidc/corp/start", ""))
	cookies := w.Result().Cookies()
	if w.Code != 302 || w.Header().Get("Location") != "https://idp.example/authorize?state=s" || len(cookies) != 1 ||
		cookies[0].Name != oidcCookie || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteLaxMode ||
		cookies[0].Path != "/api/v1/auth/oidc/" {
		t.Fatalf("start: %d %v", w.Code, w.Header())
	}
	callback := func(cookie string) (string, bool, bool) {
		t.Helper()
		w := serve(h, oidcRequest("/api/v1/auth/oidc/corp/callback?code=c&state=s", cookie))
		if w.Code != 302 {
			t.Fatalf("callback: %d %s", w.Code, w.Body)
		}
		var session, cleared bool
		for _, c := range w.Result().Cookies() {
			session = session || (c.Name == sessionCookie && c.Value == "session-token")
			cleared = cleared || (c.Name == oidcCookie && c.MaxAge < 0)
		}
		return w.Header().Get("Location"), session, cleared
	}
	if location, session, cleared := callback("signed-state"); location != "/" || !session || !cleared {
		t.Fatalf("success: %s session=%v cleared=%v", location, session, cleared)
	}
	if location, session, cleared := callback("forged"); location != "/#signin-error=invalid_credentials" || session || !cleared {
		t.Fatalf("forged state: %s session=%v cleared=%v", location, session, cleared)
	}
	if location, _, _ := callback(""); location != "/#signin-error=invalid_credentials" {
		t.Fatalf("missing state: %s", location)
	}
	// Policy refusals keep their code; unknown codes are not echoed.
	b.err = &Problem{Status: 403, Code: "no_role", Detail: "x"}
	if location, _, _ := callback("signed-state"); location != "/#signin-error=no_role" {
		t.Fatalf("no_role: %s", location)
	}
	b.err = &Problem{Status: 409, Code: "conflict", Detail: "x"}
	if location, _, _ := callback("signed-state"); location != "/#signin-error=invalid_credentials" {
		t.Fatalf("unknown code: %s", location)
	}
}

// TestOIDCProvidersHaveNoUnauthenticatedMode: provider administration needs
// a credential; forged forward-auth headers do not authenticate (IAM-001).
func TestOIDCProvidersHaveNoUnauthenticatedMode(t *testing.T) {
	b := &oidcBackend{}
	h := handlerFor(t, b)
	r := request("GET", "/api/v1/auth/oidc-providers", "")
	r.Header.Del("Cookie")
	r.Header.Set("Remote-User", "owner")
	r.Header.Set("Remote-Groups", "owners")
	checkProblem(t, serve(h, r), 401, "unauthenticated")
	if len(b.calls) != 0 {
		t.Fatalf("backend reached without a credential: %v", b.calls)
	}
	if w := serve(h, request("GET", "/api/v1/auth/oidc-providers", "")); w.Code != 200 || len(b.calls) != 1 {
		t.Fatalf("session list: %d %v", w.Code, b.calls)
	}
}

// TestOIDCUnavailableWithoutBackend: a backend without OIDC reports 404.
func TestOIDCUnavailableWithoutBackend(t *testing.T) {
	h := handlerFor(t, &fakeBackend{})
	checkProblem(t, serve(h, oidcRequest("/api/v1/auth/oidc/corp/start", "")), 404, "not_found")
}
