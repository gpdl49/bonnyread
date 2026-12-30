package api

import (
	"context"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// forwardBackend trusts 10.0.0.0/8 and maps any asserted user except
// "owner" to a member principal.
type forwardBackend struct {
	fakeBackend
	policy     identity.ForwardAuthPolicy
	assertions []identity.ForwardAuthAssertion
}

func newForwardBackend(enabled bool) *forwardBackend {
	return &forwardBackend{policy: identity.ForwardAuthPolicy{TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
		Enabled: enabled, UserHeader: "Remote-User", GroupsHeader: "Remote-Groups", EmailHeader: "Remote-Email", NameHeader: "Remote-Name"}}
}

func (b *forwardBackend) ForwardAuthPolicy() identity.ForwardAuthPolicy { return b.policy }

func (b *forwardBackend) AuthenticateForwardAuth(_ context.Context, a identity.ForwardAuthAssertion) (access.Principal, error) {
	b.assertions = append(b.assertions, a)
	if a.User == "owner" {
		// The session user of fakeBackend.
		return access.Principal{UserID: "owner", Username: "owner", Kind: "human", Grants: []string{"*"}, CredentialKind: access.CredentialForwardAuth}, nil
	}
	return access.Principal{UserID: a.User, Username: a.User, Kind: "human", Grants: []string{"library:read"}, CredentialKind: access.CredentialForwardAuth}, nil
}

func (b *forwardBackend) GetForwardAuthSettings(context.Context) (gen.ForwardAuthSettings, error) {
	return gen.ForwardAuthSettings{}, nil
}

func (b *forwardBackend) ReplaceForwardAuthSettings(context.Context, gen.ForwardAuthSettingsInput) (gen.ForwardAuthSettings, error) {
	return gen.ForwardAuthSettings{}, nil
}

func forwardRequest(peer, user string, session bool) *http.Request {
	r := request("GET", "/api/v1/auth/me", "")
	if !session {
		r.Header.Del("Cookie")
	}
	r.RemoteAddr = peer + ":40000"
	if user != "" {
		r.Header.Set("Remote-User", user)
		r.Header.Set("Remote-Groups", "family, staff ,")
	}
	return r
}

// TestForwardAuthHonouredOnlyFromTrustedProxies: trusted headers
// authenticate only when forward-auth is on and the TCP peer is inside
// BONNYREAD_TRUSTED_PROXIES; from anywhere else they are ignored (IAM-001, IAM-046).
func TestForwardAuthHonouredOnlyFromTrustedProxies(t *testing.T) {
	off := newForwardBackend(false)
	checkProblem(t, serve(handlerFor(t, off), forwardRequest("10.0.0.5", "alice", false)), 401, "unauthenticated")
	b := newForwardBackend(true)
	h := handlerFor(t, b)
	for _, peer := range []string{"127.0.0.1", "192.168.1.9", "[::1]"} {
		r := forwardRequest(strings.Trim(peer, "[]"), "alice", false)
		r.RemoteAddr = peer + ":40000"
		r.Header.Set("X-Forwarded-For", "10.0.0.5")
		checkProblem(t, serve(h, r), 401, "unauthenticated")
	}
	if len(off.assertions)+len(b.assertions) != 0 {
		t.Fatalf("untrusted headers reached the backend: %v %v", off.assertions, b.assertions)
	}
	// The fake has no identity backend, so 501 means authentication passed.
	if w := serve(h, forwardRequest("10.0.0.5", "alice", false)); w.Code != 501 {
		t.Fatalf("trusted proxy: %d %s", w.Code, w.Body)
	}
	if a := b.assertions[0]; a.User != "alice" || len(a.Groups) != 2 || a.Groups[0] != "family" || a.Groups[1] != "staff" {
		t.Fatalf("assertion %+v", a)
	}
	// A trusted request without the user header falls back to credentials.
	checkProblem(t, serve(h, forwardRequest("10.0.0.5", "", false)), 401, "unauthenticated")
}

// TestForwardAuthAmbiguousCredentials: a trusted user header together with a
// credential for a different user, or a repeated user header, is refused
// with 400 ambiguous_credentials (IAM-048).
func TestForwardAuthAmbiguousCredentials(t *testing.T) {
	b := newForwardBackend(true)
	h := handlerFor(t, b)
	checkProblem(t, serve(h, forwardRequest("10.0.0.5", "alice", true)), 400, "ambiguous_credentials")
	if w := serve(h, forwardRequest("10.0.0.5", "owner", true)); w.Code != 501 {
		t.Fatalf("same user: %d %s", w.Code, w.Body)
	}
	r := forwardRequest("10.0.0.5", "alice", false)
	r.Header.Add("Remote-User", "bob")
	checkProblem(t, serve(h, r), 400, "ambiguous_credentials")
	r = forwardRequest("10.0.0.5", "alice", false)
	r.Header.Set("Authorization", "Bearer brk_other")
	checkProblem(t, serve(h, r), 401, "unauthenticated")
}

// TestForwardAuthStillRejectsQueryCredentialsAndCrossOrigin: forward-auth
// does not relax IAM-003 or IAM-009.
func TestForwardAuthStillRejectsQueryCredentialsAndCrossOrigin(t *testing.T) {
	b := newForwardBackend(true)
	h := handlerFor(t, b)
	r := forwardRequest("10.0.0.5", "alice", false)
	r.URL.RawQuery = "token=fixture-secret"
	checkProblem(t, serve(h, r), 400, "query_credential_rejected")
	post := request("POST", "/api/v1/pairing/secrets", `{}`)
	post.Header.Del("Cookie")
	post.Header.Del("Origin")
	post.RemoteAddr = "10.0.0.5:40000"
	post.Header.Set("Remote-User", "alice")
	checkProblem(t, serve(h, post), 403, "csrf_rejected")
}

func TestClientIPHonoursForwardedForOnlyFromTrustedProxies(t *testing.T) {
	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	for _, tc := range []struct{ peer, xff, want string }{
		{"10.0.0.5", "198.51.100.1, 203.0.113.7", "203.0.113.7"},
		{"10.0.0.5", "203.0.113.7, 10.0.0.9", "203.0.113.7"},
		{"10.0.0.5", "garbage, 10.0.0.9", "10.0.0.9"},
		{"10.0.0.5", "", "10.0.0.5"},
		{"192.168.1.9", "203.0.113.7", "192.168.1.9"},
	} {
		r := request("GET", "/", "")
		r.RemoteAddr = tc.peer + ":1"
		if tc.xff != "" {
			r.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := clientIP(r, proxies); got != tc.want {
			t.Errorf("clientIP(%s, %q) = %s, want %s", tc.peer, tc.xff, got, tc.want)
		}
	}
}
