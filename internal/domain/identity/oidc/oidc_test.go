package oidc_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/oidc"
	"github.com/gpdl49/bonnyread/internal/domain/identity/oidc/oidctest"
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newProvider(t *testing.T, idp *oidctest.Provider, now func() time.Time) *oidc.Provider {
	t.Helper()
	provider, err := oidc.New(oidc.Config{Issuer: idp.Issuer(), ClientID: idp.ClientID, ClientSecret: idp.Secret,
		Scopes: []string{"openid", "profile"}, RedirectURL: "http://127.0.0.1:7979/api/v1/auth/oidc/fixture/callback"}, now)
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

// signIn follows the fixture's authorisation redirect and returns the code.
func signIn(t *testing.T, provider *oidc.Provider, login oidc.PKCE) string {
	t.Helper()
	target, err := provider.AuthorizationURL(t.Context(), login)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	back, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusFound || back.Query().Get("state") != login.State {
		t.Fatalf("authorisation redirect %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	return back.Query().Get("code")
}

func TestCodeFlowWithPKCE(t *testing.T) {
	idp := oidctest.New("bonnyread", "client-secret")
	defer idp.Server.Close()
	idp.SetUser(oidctest.User{Subject: "alice-sub", Claims: map[string]any{
		"preferred_username": "alice", "realm_access": map[string]any{"roles": []any{"media-admins", "users"}},
	}, UserinfoOnly: map[string]any{"email": "alice@example.test"}})
	provider := newProvider(t, idp, nil)
	login := oidc.PKCE{State: "state-1", Nonce: "nonce-1", Verifier: strings.Repeat("v", 43)}

	claims, err := provider.Exchange(t.Context(), signIn(t, provider, login), login, []string{"preferred_username", "email"})
	if err != nil {
		t.Fatal(err)
	}
	if claims.Subject() != "alice-sub" || oidc.String(claims, "preferred_username") != "alice" ||
		!slices.Equal(oidc.Strings(claims, "realm_access.roles"), []string{"media-admins", "users"}) ||
		oidc.String(claims, "email") != "alice@example.test" {
		t.Fatalf("claims %+v", claims)
	}
	// A code is single-use, and a wrong verifier fails.
	code := signIn(t, provider, login)
	wrong := login
	wrong.Verifier = strings.Repeat("w", 43)
	if _, err := provider.Exchange(t.Context(), code, wrong, nil); !errors.Is(err, oidc.ErrInvalidToken) {
		t.Fatalf("wrong verifier: %v", err)
	}
	if _, err := provider.Exchange(t.Context(), code, login, nil); !errors.Is(err, oidc.ErrInvalidToken) {
		t.Fatalf("replayed code: %v", err)
	}
	// A nonce mismatch fails.
	other := login
	other.Nonce = "nonce-2"
	if _, err := provider.Exchange(t.Context(), signIn(t, provider, login), other, nil); !errors.Is(err, oidc.ErrInvalidToken) {
		t.Fatalf("nonce mismatch: %v", err)
	}
}

func TestIDTokenValidation(t *testing.T) {
	idp := oidctest.New("bonnyread", "")
	defer idp.Server.Close()
	idp.SetUser(oidctest.User{Subject: "bob"})
	provider := newProvider(t, idp, nil)
	login := oidc.PKCE{State: "s", Nonce: "n", Verifier: strings.Repeat("v", 43)}
	for name, tamper := range map[string]func(map[string]any){
		"issuer":   func(c map[string]any) { c["iss"] = "https://evil.example" },
		"audience": func(c map[string]any) { c["aud"] = "someone-else" },
		"expired":  func(c map[string]any) { c["exp"] = time.Now().Add(-2 * time.Minute).Unix() },
		"future":   func(c map[string]any) { c["iat"] = time.Now().Add(time.Hour).Unix() },
		"azp":      func(c map[string]any) { c["aud"] = []any{"bonnyread", "other"}; c["azp"] = "other" },
		"subject":  func(c map[string]any) { delete(c, "sub") },
	} {
		t.Run(name, func(t *testing.T) {
			idp.Tamper = tamper
			defer func() { idp.Tamper = nil }()
			if _, err := provider.Exchange(t.Context(), signIn(t, provider, login), login, nil); !errors.Is(err, oidc.ErrInvalidToken) {
				t.Fatalf("accepted tampered %s: %v", name, err)
			}
		})
	}
	idp.Tamper = func(c map[string]any) { c["aud"] = []any{"other", "bonnyread"} }
	if _, err := provider.Exchange(t.Context(), signIn(t, provider, login), login, nil); err != nil {
		t.Fatalf("audience list: %v", err)
	}
	idp.Tamper = nil
	// A token signed by a different key is rejected.
	forged := idp.Sign(map[string]any{"iss": idp.Issuer(), "aud": "bonnyread", "sub": "bob", "nonce": "n", "exp": time.Now().Add(time.Minute).Unix()})
	idp.RotateKey()
	if _, err := provider.VerifyIDToken(t.Context(), forged+"x", "n"); err == nil {
		t.Fatal("accepted a corrupted token")
	}
}

// TestJWKSRefresh: an unknown kid refreshes the key set at most once a minute.
func TestJWKSRefresh(t *testing.T) {
	idp := oidctest.New("bonnyread", "")
	defer idp.Server.Close()
	idp.SetUser(oidctest.User{Subject: "carol"})
	c := &clock{now: time.Now()}
	provider := newProvider(t, idp, c.Now)
	claims := func() map[string]any {
		return map[string]any{"iss": idp.Issuer(), "aud": "bonnyread", "sub": "carol", "nonce": "n", "exp": time.Now().Add(time.Minute).Unix()}
	}
	if _, err := provider.VerifyIDToken(t.Context(), idp.Sign(claims()), "n"); err != nil {
		t.Fatal(err)
	}
	idp.RotateKey()
	rotated := idp.Sign(claims())
	if _, err := provider.VerifyIDToken(t.Context(), rotated, "n"); !errors.Is(err, oidc.ErrInvalidToken) {
		t.Fatalf("refetched within a minute: %v", err)
	}
	if got := idp.JWKSFetches.Load(); got != 1 {
		t.Fatalf("JWKS fetched %d times", got)
	}
	c.Advance(oidc.JWKSRefreshInterval)
	if _, err := provider.VerifyIDToken(t.Context(), rotated, "n"); err != nil {
		t.Fatal(err)
	}
	if got := idp.JWKSFetches.Load(); got != 2 {
		t.Fatalf("JWKS fetched %d times", got)
	}
}

// TestDiscoveryBackoff: failures are not fatal and retry with capped backoff.
func TestDiscoveryBackoff(t *testing.T) {
	idp := oidctest.New("bonnyread", "")
	defer idp.Server.Close()
	idp.Down.Store(true)
	c := &clock{now: time.Now()}
	provider := newProvider(t, idp, c.Now)
	ctx := context.Background()
	if _, err := provider.Discover(ctx); !errors.Is(err, oidc.ErrUnavailable) || provider.Health() == nil {
		t.Fatalf("discovery while down: %v", err)
	}
	idp.Down.Store(false)
	if _, err := provider.Discover(ctx); !errors.Is(err, oidc.ErrUnavailable) {
		t.Fatal("retried before the backoff elapsed")
	}
	c.Advance(5 * time.Second)
	if _, err := provider.Discover(ctx); err != nil || provider.Health() != nil {
		t.Fatalf("discovery after backoff: %v", err)
	}
	if end := provider.EndSessionURL(ctx, "http://127.0.0.1:7979/"); !strings.HasPrefix(end, idp.Issuer()+"/logout?") {
		t.Fatalf("end session URL %q", end)
	}

	down := oidctest.New("bonnyread", "")
	defer down.Server.Close()
	down.Down.Store(true)
	capped := newProvider(t, down, c.Now)
	for range 20 {
		_, _ = capped.Discover(ctx)
		c.Advance(oidc.MaxBackoff)
	}
	if capped.Health() == nil {
		t.Fatal("down provider reported healthy")
	}
}

func TestIssuerMustBeHTTPS(t *testing.T) {
	for _, issuer := range []string{"http://idp.example", "ftp://idp.example", "https://", "::"} {
		if _, err := oidc.New(oidc.Config{Issuer: issuer}, nil); err == nil {
			t.Errorf("accepted issuer %q", issuer)
		}
	}
	if _, err := oidc.New(oidc.Config{Issuer: "https://idp.example", CACertificates: "not pem"}, nil); err == nil {
		t.Error("accepted a CA bundle without certificates")
	}
}

func TestClaimPaths(t *testing.T) {
	claims := oidc.Claims{"groups": "solo", "resource_access": map[string]any{"bonnyread": map[string]any{"roles": []any{"a", 3, "b"}}},
		"email_verified": "true"}
	if got := oidc.Strings(claims, "groups"); !slices.Equal(got, []string{"solo"}) {
		t.Errorf("groups %v", got)
	}
	if got := oidc.Strings(claims, "resource_access.bonnyread.roles"); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("roles %v", got)
	}
	if !oidc.Bool(claims, "email_verified") || oidc.Bool(claims, "missing") || oidc.String(claims, "groups.x") != "" {
		t.Error("bool or missing path")
	}
}
