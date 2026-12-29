package app

import (
	"net/url"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// TestOIDCLogout covers RP-initiated logout (IAM-038): an OIDC session's
// logout returns the provider's end-session URL; other sessions get 204.
func TestOIDCLogout(t *testing.T) {
	checkPlatformEngines(t, testOIDCLogout)
}

func testOIDCLogout(t *testing.T, database store.DatabaseConfig) {
	h := openIdentityApp(t, func(c *Config) { c.Database = database })
	idp := newFixtureIdP(t, h)
	owner := h.login()
	rules := []any{map[string]any{"claimValue": "family", "role": "requester"}}
	h.expect(h.send("POST", "/api/v1/auth/oidc-providers", oidcProviderBody("corp", idp.Issuer(),
		map[string]any{"groupRules": rules}), cookieCredential(owner)), 201, "")

	session := h.expectSignedIn(h.oidcSignIn("corp", idp, alice("family")))
	w := h.send("POST", "/api/v1/auth/logout", "", cookieCredential(session))
	h.expect(w, 200, "")
	if cookie := w.Header().Get("Set-Cookie"); !strings.Contains(cookie, "Max-Age=0") {
		t.Fatalf("logout cookie %q", cookie)
	}
	result := decode[struct{ EndSessionUrl string }](t, w)
	u, err := url.Parse(result.EndSessionUrl)
	if err != nil || u.Scheme+"://"+u.Host+u.Path != idp.Issuer()+"/logout" {
		t.Fatalf("end-session URL %q", result.EndSessionUrl)
	}
	if q := u.Query(); q.Get("client_id") != oidcClientID || q.Get("post_logout_redirect_uri") != identityOrigin+"/" {
		t.Fatalf("end-session query %v", q)
	}
	h.expect(h.send("GET", "/api/v1/auth/me", "", cookieCredential(session)), 401, "")
	if audits := h.audit("auth.logout"); len(audits) != 1 {
		t.Fatalf("logout audits %d", len(audits))
	}

	// A password session has no provider session to end.
	h.expect(h.send("POST", "/api/v1/auth/logout", "", cookieCredential(owner)), 204, "")
}
