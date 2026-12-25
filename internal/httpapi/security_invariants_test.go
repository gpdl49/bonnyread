package httpapi

import (
	"context"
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
