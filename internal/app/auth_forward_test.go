package app

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

const proxyPeer, outsidePeer = "10.0.0.5", "192.168.1.9"

// sendProxied sends a request from peer with extra headers (forward-auth
// and X-Forwarded-For).
func (h *identityHarness) sendProxied(peer, method, route, body string, headers map[string]string, cred credential) *httptest.ResponseRecorder {
	h.t.Helper()
	r := httptest.NewRequest(method, route, strings.NewReader(body))
	r.RemoteAddr = peer + ":50000"
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for name, value := range headers {
		r.Header.Set(name, value)
	}
	if cred.cookie != nil {
		r.AddCookie(cred.cookie)
	}
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}

func proxyHeaders(name, groups string) map[string]string {
	return map[string]string{"Remote-User": name, "Remote-Groups": groups}
}

// TestForwardAuth covers IAM-045–IAM-049: off by default, honoured only from
// BONNYREAD_TRUSTED_PROXIES, group rules with source forward_auth_group, never an
// Owner, ambiguous credentials, one audited login per day, and the client IP
// taken from X-Forwarded-For only behind a trusted proxy.
func TestForwardAuth(t *testing.T) {
	checkPlatformEngines(t, testForwardAuth)
}

func testForwardAuth(t *testing.T, database store.DatabaseConfig) {
	h := openIdentityApp(t, func(c *Config) {
		c.Database = database
		c.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	})
	h.rotatePeers = true
	if h.core.loopbackOnly {
		t.Fatal("a trusted proxy left the server loopback-only")
	}
	// Not loopback-only, so the Owner enrols TOTP first (IAM-024).
	owner := h.login()
	h.enrol(owner)
	me := func(peer string, headers map[string]string, cred credential) *httptest.ResponseRecorder {
		return h.sendProxied(peer, "GET", "/api/v1/auth/me", "", headers, cred)
	}

	settings := decode[struct {
		Enabled        bool
		UserHeader     string
		TrustedProxies []string
	}](t, h.send("GET", "/api/v1/auth/forward-auth", "", cookieCredential(owner)))
	if settings.Enabled || settings.UserHeader != "Remote-User" || len(settings.TrustedProxies) != 1 || settings.TrustedProxies[0] != "10.0.0.0/8" {
		t.Fatalf("default settings %+v", settings)
	}
	// Off by default: trusted headers do nothing (IAM-045).
	h.expect(me(proxyPeer, proxyHeaders("alice", "family"), credential{}), 401, "unauthenticated")

	// Owner or Admin cannot be assigned (IAM-048).
	h.expect(h.send("PUT", "/api/v1/auth/forward-auth", `{"enabled":true,"defaultRole":"admin"}`, cookieCredential(owner)), 400, "")
	h.expect(h.send("PUT", "/api/v1/auth/forward-auth", `{"enabled":true,"groupRules":[{"claimValue":"x","role":"owner"}]}`, cookieCredential(owner)), 400, "")
	h.expect(h.send("PUT", "/api/v1/auth/forward-auth", `{"enabled":true,"userHeader":"Authorization"}`, cookieCredential(owner)), 422, "validation_failed")
	admin := h.addUser("fwd-admin", user.RoleAdmin)
	adminSession := h.loginAs(admin.Username)
	h.enrolUser(adminSession, admin.Username)
	h.expect(h.send("PUT", "/api/v1/auth/forward-auth", `{"enabled":true}`, cookieCredential(adminSession)), 403, "forbidden")
	h.expect(h.send("PUT", "/api/v1/auth/forward-auth",
		`{"enabled":true,"jit":true,"matchByUsername":true,"groupRules":[{"claimValue":"family","role":"requester","scope":{"kinds":["movie"]}},{"claimValue":"staff","role":"manager"}]}`,
		cookieCredential(owner)), 200, "")
	if audits := h.audit("auth_settings.forward_auth_changed"); len(audits) != 1 {
		t.Fatalf("%d settings audits", len(audits))
	}

	// JIT user from the trusted proxy (IAM-047, IAM-049).
	w := me(proxyPeer, proxyHeaders("alice", "family, other"), credential{})
	h.expect(w, 200, "")
	if kind := decode[struct{ CredentialKind string }](t, w).CredentialKind; kind != "forward_auth" {
		t.Fatalf("credential kind %s", kind)
	}
	alice := h.userNamed("alice")
	rows := h.assignmentsOf(alice)
	if alice.Role != user.RoleRequester || alice.PasswordHash != "" || len(rows) != 1 || rows[0].Source != roleassignment.SourceForwardAuthGroup {
		t.Fatalf("alice %s %+v", alice.Role, rows)
	}
	loginAudits := func() int {
		n := 0
		for _, row := range h.audit("auth.login") {
			if row.Diff["method"] == "forward_auth" && row.Outcome == auditevent.OutcomeOk {
				n++
			}
		}
		return n
	}
	h.expect(me(proxyPeer, proxyHeaders("alice", "family, other"), credential{}), 200, "")
	h.expect(me(proxyPeer, proxyHeaders("alice", "family"), credential{}), 200, "")
	if n := loginAudits(); n != 1 {
		t.Fatalf("%d forward-auth logins audited, want 1 per day", n)
	}
	h.advance(25 * 60 * 60 * 1e9)
	h.expect(me(proxyPeer, proxyHeaders("alice", "family"), credential{}), 200, "")
	if n := loginAudits(); n != 2 {
		t.Fatalf("%d forward-auth logins audited after a day", n)
	}

	// Untrusted peers' headers are ignored (IAM-046).
	h.expect(me(outsidePeer, proxyHeaders("alice", "family"), credential{}), 401, "unauthenticated")
	h.expect(me("127.0.0.1", proxyHeaders("alice", "family"), credential{}), 401, "unauthenticated")

	// A trusted header with another user's credential is ambiguous (IAM-048).
	h.expect(me(proxyPeer, proxyHeaders("alice", "family"), cookieCredential(owner)), 400, "ambiguous_credentials")
	// The same user through both is fine (match by username).
	carol := h.addUser("carol", user.RoleMember)
	carolSession := h.loginAs(carol.Username)
	h.expect(me(proxyPeer, proxyHeaders("carol", ""), cookieCredential(carolSession)), 200, "")
	if rows := h.assignmentsOf(h.userNamed("carol")); len(rows) != 1 || rows[0].Source != roleassignment.SourceManual {
		t.Fatalf("carol %+v", rows)
	}

	// Never an Owner (IAM-048); the refusal is audited once.
	denied := len(h.audit("auth.login"))
	h.expect(me(proxyPeer, proxyHeaders("fixture-owner", "staff"), credential{}), 401, "unauthenticated")
	h.expect(me(proxyPeer, proxyHeaders("fixture-owner", "staff"), credential{}), 401, "unauthenticated")
	if got := h.audit("auth.login"); len(got) != denied+1 || got[len(got)-1].Diff["reason"] != "owner_refused" {
		t.Fatalf("owner refusal audit: %d new", len(got)-denied)
	}

	// Unsafe requests still need the same origin, and session-only
	// operations refuse forward-auth (IAM-009).
	h.expect(h.sendProxied(proxyPeer, "POST", "/api/v1/pairing/secrets", `{}`, proxyHeaders("alice", "family"), credential{}), 403, "csrf_rejected")
	headers := proxyHeaders("alice", "family")
	headers["Origin"] = identityOrigin
	h.expect(h.sendProxied(proxyPeer, "POST", "/api/v1/pairing/secrets", `{}`, headers, credential{}), 403, "")

	// Leaving every group removes the assignment and refuses (IAM-035).
	h.expect(me(proxyPeer, proxyHeaders("alice", ""), credential{}), 401, "unauthenticated")
	if rows := h.assignmentsOf(h.userNamed("alice")); len(rows) != 0 {
		t.Fatalf("alice kept %+v", rows)
	}
	h.expect(me(proxyPeer, proxyHeaders("alice", "staff"), credential{}), 200, "")
	if h.userNamed("alice").Role != user.RoleManager {
		t.Fatal("alice was not synced to the staff rule")
	}

	// X-Forwarded-For is honoured only from a trusted proxy (IAM-090).
	bad := loginBody("carol", "wrong password here")
	h.sendProxied(proxyPeer, "POST", "/api/v1/auth/login", bad, map[string]string{"Origin": identityOrigin, "X-Forwarded-For": "198.51.100.1, 203.0.113.7"}, credential{})
	h.sendProxied(outsidePeer, "POST", "/api/v1/auth/login", bad, map[string]string{"Origin": identityOrigin, "X-Forwarded-For": "203.0.113.8"}, credential{})
	logins := h.audit("auth.login")
	if ip := logins[len(logins)-2].IP; ip != "203.0.113.7" {
		t.Fatalf("proxied login IP %q", ip)
	}
	if ip := logins[len(logins)-1].IP; ip != outsidePeer {
		t.Fatalf("direct login IP %q", ip)
	}

	// Turning it off stops honouring the headers.
	h.expect(h.send("PUT", "/api/v1/auth/forward-auth", `{"enabled":false}`, cookieCredential(owner)), 200, "")
	h.expect(me(proxyPeer, proxyHeaders("alice", "staff"), credential{}), 401, "unauthenticated")
}

// TestForwardAuthNeedsTrustedProxies: enabling forward-auth without
// BONNYREAD_TRUSTED_PROXIES is refused (IAM-046), and JIT is off by default.
func TestForwardAuthNeedsTrustedProxies(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := h.login()
	h.expect(h.send("PUT", "/api/v1/auth/forward-auth", `{"enabled":true}`, cookieCredential(owner)), 422, "validation_failed")

	proxied := openIdentityApp(t, func(c *Config) { c.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")} })
	session := proxied.login()
	proxied.enrol(session)
	proxied.expect(proxied.send("PUT", "/api/v1/auth/forward-auth", `{"enabled":true,"defaultRole":"viewer"}`, cookieCredential(session)), 200, "")
	proxied.expect(proxied.sendProxied(proxyPeer, "GET", "/api/v1/auth/me", "", proxyHeaders("dave", ""), credential{}), 401, "unauthenticated")
	if exists, _ := proxied.core.store.Catalog.User.Query().Where(user.UsernameFoldedEQ("dave")).Exist(t.Context()); exists {
		t.Fatal("JIT created a user while off")
	}
}

// enrolUser enrols TOTP for a non-Owner session.
func (h *identityHarness) enrolUser(c *http.Cookie, name string) {
	h.t.Helper()
	w := h.send("POST", "/api/v1/auth/totp/enrolment", "", cookieCredential(c))
	h.expect(w, 201, "")
	enrolment := decode[struct{ Secret string }](h.t, w)
	secret, err := base32NoPad.DecodeString(enrolment.Secret)
	if err != nil {
		h.t.Fatal(err)
	}
	h.expect(h.send("POST", "/api/v1/auth/totp/enrolment/confirm", `{"code":"`+h.code(secret, 0)+`"}`, cookieCredential(c)), 200, "")
}
