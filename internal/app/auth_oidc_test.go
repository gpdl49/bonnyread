package app

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"

	identityservice "github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/oidc/oidctest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

const oidcClientID, oidcClientSecret = "bonnyread-fixture", "fixture-client-secret"

func newFixtureIdP(t *testing.T, h *identityHarness) *oidctest.Provider {
	t.Helper()
	idp := oidctest.New(oidcClientID, oidcClientSecret)
	idp.Now = h.core.clock
	t.Cleanup(idp.Server.Close)
	return idp
}

func oidcProviderBody(slug, issuer string, extra map[string]any) string {
	body := map[string]any{"slug": slug, "displayName": "Fixture " + slug, "issuer": issuer, "clientId": oidcClientID,
		"clientSecret": oidcClientSecret, "claims": map[string]any{"groups": "groups"}}
	for k, v := range extra {
		body[k] = v
	}
	data, _ := json.Marshal(body)
	return string(data)
}

type oidcResult struct {
	location string
	session  *http.Cookie
	cleared  bool
}

// oidcSignIn runs start → fixture authorise → callback, as a browser would.
func (h *identityHarness) oidcSignIn(slug string, idp *oidctest.Provider, user oidctest.User) oidcResult {
	h.t.Helper()
	idp.SetUser(user)
	start := h.send("GET", "/api/v1/auth/oidc/"+slug+"/start", "", credential{})
	if start.Code != http.StatusFound {
		h.t.Fatalf("start: %d %s", start.Code, start.Body)
	}
	var state *http.Cookie
	for _, c := range start.Result().Cookies() {
		if c.Name == "bonnyread_oidc" {
			state = c
		}
	}
	if state == nil || !state.HttpOnly || state.SameSite != http.SameSiteLaxMode || state.Path != "/api/v1/auth/oidc/" {
		h.t.Fatalf("state cookie %+v", state)
	}
	authorize := start.Header().Get("Location")
	if !strings.HasPrefix(authorize, idp.Issuer()+"/authorize?") || !strings.Contains(authorize, "code_challenge_method=S256") {
		h.t.Fatalf("authorize URL %s", authorize)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(authorize)
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	callback, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusFound || callback.Path != "/api/v1/auth/oidc/"+slug+"/callback" {
		h.t.Fatalf("authorize: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	return h.oidcCallback(callback.RequestURI(), state)
}

func (h *identityHarness) oidcCallback(route string, state *http.Cookie) oidcResult {
	h.t.Helper()
	w := h.send("GET", route, "", cookieCredential(state))
	if w.Code != http.StatusFound {
		h.t.Fatalf("callback: %d %s", w.Code, w.Body)
	}
	result := oidcResult{location: w.Header().Get("Location")}
	for _, c := range w.Result().Cookies() {
		switch {
		case c.Name == "bonnyread_oidc" && c.MaxAge < 0:
			result.cleared = true
		case c.Name == "__Host-br_session" && c.Value != "":
			result.session = c
		}
	}
	if !result.cleared {
		h.t.Fatal("callback did not clear the state cookie")
	}
	return result
}

func (h *identityHarness) expectSignInError(result oidcResult, code string) {
	h.t.Helper()
	if result.location != "/#signin-error="+code || result.session != nil {
		h.t.Fatalf("got %+v, want sign-in error %s", result, code)
	}
}

func (h *identityHarness) expectSignedIn(result oidcResult) *http.Cookie {
	h.t.Helper()
	if result.location != "/" || result.session == nil {
		h.t.Fatalf("got %+v, want a session", result)
	}
	h.expect(h.send("GET", "/api/v1/auth/me", "", cookieCredential(result.session)), 200, "")
	return result.session
}

func (h *identityHarness) userNamed(name string) *ent.User {
	h.t.Helper()
	u, err := h.core.store.Catalog.User.Query().Where(user.UsernameFoldedEQ(identityservice.FoldUsername(name))).Only(h.t.Context())
	if err != nil {
		h.t.Fatalf("user %s: %v", name, err)
	}
	return u
}

func (h *identityHarness) assignmentsOf(u *ent.User) []*ent.RoleAssignment {
	h.t.Helper()
	rows, err := identityservice.LoadAssignments(h.t.Context(), h.core.store.Catalog, u.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

func alice(groups ...string) oidctest.User {
	return oidctest.User{Subject: "alice-sub", Claims: map[string]any{"preferred_username": "alice", "name": "Alice", "groups": groups}}
}

// TestOIDCSignInGroupSync covers F2 and IAM-030–IAM-037 against the fixture
// provider: JIT provisioning, group sync on every login, the default role,
// no_role, JIT off with pre-linked users, and provider administration.
func TestOIDCSignInGroupSync(t *testing.T) {
	checkPlatformEngines(t, testOIDCSignInGroupSync)
}

func testOIDCSignInGroupSync(t *testing.T, database store.DatabaseConfig) {
	h := openIdentityApp(t, func(c *Config) { c.Database = database })
	h.rotatePeers = true
	ctx := t.Context()
	idp := newFixtureIdP(t, h)
	owner := h.login()

	// Administration: Owner only; rules may not assign Owner (IAM-036).
	h.expect(h.send("POST", "/api/v1/auth/oidc-providers", oidcProviderBody("corp", idp.Issuer(),
		map[string]any{"groupRules": []any{map[string]any{"claimValue": "x", "role": "owner"}}}), cookieCredential(owner)), 400, "")
	h.expect(h.send("POST", "/api/v1/auth/oidc-providers", oidcProviderBody("Bad Slug", idp.Issuer(), nil), cookieCredential(owner)), 400, "validation_failed")
	h.expect(h.send("POST", "/api/v1/auth/oidc-providers", oidcProviderBody("corp", "http://idp.example", nil), cookieCredential(owner)), 422, "validation_failed")
	rules := []any{
		map[string]any{"claimValue": "media-admins", "role": "admin"},
		map[string]any{"claimValue": "family", "role": "requester", "scope": map[string]any{"kinds": []string{"movie"}}},
	}
	w := h.send("POST", "/api/v1/auth/oidc-providers", oidcProviderBody("corp", idp.Issuer(), map[string]any{"groupRules": rules}), cookieCredential(owner))
	h.expect(w, 201, "")
	if strings.Contains(w.Body.String(), oidcClientSecret) {
		t.Fatal("the client secret was returned")
	}
	created := decode[struct {
		Id              string
		HasClientSecret bool
		RedirectUri     string
		Scopes          []string
		Jit             bool
	}](t, w)
	if !created.HasClientSecret || created.RedirectUri != identityOrigin+"/api/v1/auth/oidc/corp/callback" || !created.Jit ||
		!slices.Equal(created.Scopes, []string{"openid", "profile", "email", "groups"}) {
		t.Fatalf("created provider %+v", created)
	}
	h.expect(h.send("POST", "/api/v1/auth/oidc-providers", oidcProviderBody("corp", idp.Issuer(), nil), cookieCredential(owner)), 409, "conflict")
	if audits := h.audit("auth_settings.oidc_created"); len(audits) != 1 || strings.Contains(string(mustJSON(t, audits[0].Diff)), oidcClientSecret) {
		t.Fatalf("provider creation audit %+v", audits)
	}
	admin := h.addUser("oidc-admin", user.RoleAdmin)
	adminSession := h.loginAs(admin.Username)
	h.expect(h.send("GET", "/api/v1/auth/oidc-providers", "", cookieCredential(adminSession)), 200, "")
	h.expect(h.send("POST", "/api/v1/auth/oidc-providers", oidcProviderBody("other", idp.Issuer(), nil), cookieCredential(adminSession)), 403, "forbidden")

	meta := decode[struct {
		SignInMethods []string
		OidcProviders []struct{ Slug, DisplayName string }
	}](t, h.send("GET", "/api/v1/meta", "", credential{}))
	if !slices.Contains(meta.SignInMethods, "oidc") || len(meta.OidcProviders) != 1 || meta.OidcProviders[0].Slug != "corp" {
		t.Fatalf("meta %+v", meta)
	}

	// JIT provisioning with a scoped rule (IAM-034, IAM-037).
	session := h.expectSignedIn(h.oidcSignIn("corp", idp, alice("family")))
	u := h.userNamed("alice")
	if u.Role != user.RoleRequester || u.PasswordHash != "" {
		t.Fatalf("alice: role %s, password set %v", u.Role, u.PasswordHash != "")
	}
	rows := h.assignmentsOf(u)
	if len(rows) != 1 || rows[0].Source != roleassignment.SourceOidcGroup || !slices.Equal(rows[0].Kinds, []string{"movie"}) || rows[0].SourceRuleID == "" {
		t.Fatalf("alice assignments %+v", rows)
	}
	logins := h.audit("auth.login")
	if last := logins[len(logins)-1]; last.Outcome != auditevent.OutcomeOk || last.Diff["method"] != "oidc" {
		t.Fatalf("login audit %+v", last)
	}
	ident, err := h.core.store.Catalog.Identity.Query().Where(identity.UserIDEQ(u.ID)).Only(ctx)
	if err != nil || ident.Provider != "oidc:"+idp.Issuer() || ident.Subject != "alice-sub" || ident.Claims["username"] != "alice" {
		t.Fatalf("identity %+v: %v", ident, err)
	}

	// The next login recomputes the assignments; the old session keeps
	// working with the new rights (F2 step 5).
	version := u.PrincipalVersion
	unassigned := len(h.audit("role.unassigned"))
	h.expectSignedIn(h.oidcSignIn("corp", idp, alice("media-admins")))
	u = h.userNamed("alice")
	if u.Role != user.RoleAdmin || u.PrincipalVersion <= version || len(h.audit("role.unassigned")) != unassigned+1 {
		t.Fatalf("after group change: role %s version %d", u.Role, u.PrincipalVersion)
	}
	h.expect(h.send("GET", "/api/v1/auth/me", "", cookieCredential(session)), 200, "")
	// An unchanged login does not bump principal_version.
	version = u.PrincipalVersion
	h.expectSignedIn(h.oidcSignIn("corp", idp, alice("media-admins")))
	if h.userNamed("alice").PrincipalVersion != version {
		t.Fatal("an unchanged group sync bumped principal_version")
	}

	// Manual assignments are never touched by group sync (IAM-034).
	h.expect(h.send("POST", "/api/v1/users/"+u.ID+"/role-assignments", `{"role":"viewer"}`, cookieCredential(owner)), 201, "")
	h.expectSignedIn(h.oidcSignIn("corp", idp, alice()))
	rows = h.assignmentsOf(h.userNamed("alice"))
	if len(rows) != 1 || rows[0].Source != roleassignment.SourceManual || h.userNamed("alice").Role != user.RoleViewer {
		t.Fatalf("after leaving every group: %+v", rows)
	}

	// No rule, no manual assignment and no default role: no_role, and a
	// JIT user is not created (IAM-035).
	bob := oidctest.User{Subject: "bob-sub", Claims: map[string]any{"preferred_username": "bob"}}
	h.expectSignInError(h.oidcSignIn("corp", idp, bob), "no_role")
	if exists, _ := h.core.store.Catalog.User.Query().Where(user.UsernameFoldedEQ("bob")).Exist(ctx); exists {
		t.Fatal("a user without a role was provisioned")
	}
	denied := h.audit("auth.login")
	if last := denied[len(denied)-1]; last.Outcome != auditevent.OutcomeDenied || last.Diff["reason"] != "no_role" {
		t.Fatalf("denial audit %+v", last)
	}

	// A default role admits them; replacing without clientSecret keeps it.
	replace := func(extra map[string]any) {
		t.Helper()
		body := map[string]any{}
		_ = json.Unmarshal([]byte(oidcProviderBody("corp", idp.Issuer(), map[string]any{"groupRules": rules})), &body)
		delete(body, "clientSecret")
		for k, v := range extra {
			body[k] = v
		}
		data, _ := json.Marshal(body)
		w := h.send("PUT", "/api/v1/auth/oidc-providers/"+created.Id, string(data), cookieCredential(owner))
		h.expect(w, 200, "")
		if !decode[struct{ HasClientSecret bool }](t, w).HasClientSecret {
			t.Fatal("an omitted client secret was cleared")
		}
	}
	replace(map[string]any{"defaultRole": "viewer"})
	h.expectSignedIn(h.oidcSignIn("corp", idp, bob))
	if rows := h.assignmentsOf(h.userNamed("bob")); len(rows) != 1 || rows[0].Role != roleassignment.RoleViewer || rows[0].SourceRuleID != "" {
		t.Fatalf("bob assignments %+v", rows)
	}

	// A taken username gets a suffix instead of linking (IAM-011).
	clash := oidctest.User{Subject: "clash-sub", Claims: map[string]any{"preferred_username": "fixture-owner"}}
	h.expectSignedIn(h.oidcSignIn("corp", idp, clash))
	if h.userNamed("fixture-owner-2").Role != user.RoleViewer {
		t.Fatal("the clashing user was not created with a suffix")
	}

	// JIT off: only pre-created users by username, never an Owner (IAM-037).
	replace(map[string]any{"defaultRole": "viewer", "jit": false})
	carol := oidctest.User{Subject: "carol-sub", Claims: map[string]any{"preferred_username": "Carol"}}
	h.expectSignInError(h.oidcSignIn("corp", idp, carol), "not_provisioned")
	h.addUser("carol", user.RoleMember)
	h.expectSignedIn(h.oidcSignIn("corp", idp, carol))
	if rows := h.assignmentsOf(h.userNamed("carol")); len(rows) != 1 || rows[0].Source != roleassignment.SourceManual {
		t.Fatalf("carol assignments %+v", rows)
	}
	ownerClaim := oidctest.User{Subject: "owner-sub", Claims: map[string]any{"preferred_username": "fixture-owner"}}
	h.expectSignInError(h.oidcSignIn("corp", idp, ownerClaim), "not_provisioned")

	// Disabled users and identities are refused.
	h.expect(h.send("POST", "/api/v1/users/"+h.userNamed("carol").ID+"/disable", "", cookieCredential(owner)), 200, "")
	h.expectSignInError(h.oidcSignIn("corp", idp, carol), "disabled")

	// A forged state, a missing cookie or a provider error is refused.
	login := h.send("GET", "/api/v1/auth/oidc/corp/start", "", credential{})
	state := login.Result().Cookies()[0]
	h.expectSignInError(h.oidcCallback("/api/v1/auth/oidc/corp/callback?code=x&state=forged", state), "invalid_credentials")
	h.expectSignInError(h.oidcCallback("/api/v1/auth/oidc/corp/callback?code=x&state=forged", &http.Cookie{Name: "other", Value: "x"}), "invalid_credentials")
	authorize, _ := url.Parse(login.Header().Get("Location"))
	h.expectSignInError(h.oidcCallback("/api/v1/auth/oidc/corp/callback?error=access_denied&state="+authorize.Query().Get("state"), state), "invalid_credentials")
	// A state cookie expires after 10 minutes (IAM-031).
	h.advance(11 * time.Minute)
	h.expectSignInError(h.oidcCallback("/api/v1/auth/oidc/corp/callback?code=x&state="+authorize.Query().Get("state"), state), "invalid_credentials")

	// Unknown and unreachable providers (IAM-032).
	h.expect(h.send("GET", "/api/v1/auth/oidc/missing/start", "", credential{}), 404, "not_found")
	h.expect(h.send("POST", "/api/v1/auth/oidc-providers", oidcProviderBody("down", "http://127.0.0.1:1", nil), cookieCredential(owner)), 201, "")
	h.expect(h.send("GET", "/api/v1/auth/oidc/down/start", "", credential{}), 503, "provider_unavailable")
	h.expectSignedIn(h.oidcSignIn("corp", idp, bob))

	// Deleting the provider removes its identities and rule assignments.
	aliceUser := h.userNamed("alice")
	bobUser := h.userNamed("bob")
	h.expect(h.send("DELETE", "/api/v1/auth/oidc-providers/"+created.Id, "", cookieCredential(owner)), 204, "")
	if n, _ := h.core.store.Catalog.Identity.Query().Count(ctx); n != 0 {
		t.Fatalf("%d identities remain", n)
	}
	if rows := h.assignmentsOf(bobUser); len(rows) != 0 || h.userNamed("bob").PrincipalVersion <= bobUser.PrincipalVersion {
		t.Fatalf("bob after delete: %+v", rows)
	}
	if rows := h.assignmentsOf(aliceUser); len(rows) != 1 || rows[0].Source != roleassignment.SourceManual {
		t.Fatalf("alice after delete: %+v", rows)
	}
	h.expect(h.send("GET", "/api/v1/auth/oidc/corp/start", "", credential{}), 404, "not_found")
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestOIDCBootstrapOwner covers API-101 and DEP-064: with
// BONNYREAD_BOOTSTRAP_OWNER_OIDC_GROUP and a seeded provider, the first member of the
// group to sign in becomes Owner; nobody else gets in before that, and no
// setup URL is offered.
func TestOIDCBootstrapOwner(t *testing.T) {
	idp := oidctest.New(oidcClientID, oidcClientSecret)
	t.Cleanup(idp.Server.Close)
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "oidc-secret")
	if err := os.WriteFile(secretFile, []byte(oidcClientSecret+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	seedJSON := `[{"slug":"sso","displayName":"SSO","issuer":"` + idp.Issuer() + `","clientId":"` + oidcClientID +
		`","clientSecretFile":"` + secretFile + `","claims":{"groups":"groups"},"defaultRole":"requester"}]`
	if _, err := httpapi.ParseOIDCSeed(strings.Replace(seedJSON, `"clientSecretFile"`, `"clientSecret":"inline","clientSecretFile"`, 1), os.ReadFile); err == nil {
		t.Fatal("an inline seed secret was accepted")
	}
	seeds, err := httpapi.ParseOIDCSeed(seedJSON, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	h := openIdentityApp(t, func(c *Config) {
		c.OwnerName, c.OwnerPasswordFile, c.SetupURLLog = "", "", true
		c.BootstrapOwnerOIDCGroup, c.OIDCSeed = "bonnyread-owners", seeds
	})
	idp.Now = h.core.clock
	if h.core.setupURLs.enabled {
		t.Fatal("the setup URL is enabled with BONNYREAD_BOOTSTRAP_OWNER_OIDC_GROUP")
	}
	h.expect(h.send("POST", "/api/v1/setup/claim", `{"secret":"x"}`, credential{}), 404, "not_found")

	outsider := oidctest.User{Subject: "out-sub", Claims: map[string]any{"preferred_username": "outsider", "groups": []string{"family"}}}
	h.expectSignInError(h.oidcSignIn("sso", idp, outsider), "not_provisioned")
	founder := oidctest.User{Subject: "founder-sub", Claims: map[string]any{"preferred_username": "founder", "groups": []string{"bonnyread-owners"}}}
	h.expectSignedIn(h.oidcSignIn("sso", idp, founder))
	if u := h.userNamed("founder"); u.Role != user.RoleOwner {
		t.Fatalf("founder role %s", u.Role)
	}
	// After the first Owner, the group is not special: the outsider gets the
	// provider's default role, and a second group member is not Owner.
	h.expectSignedIn(h.oidcSignIn("sso", idp, outsider))
	second := oidctest.User{Subject: "second-sub", Claims: map[string]any{"preferred_username": "second", "groups": []string{"bonnyread-owners"}}}
	h.expectSignedIn(h.oidcSignIn("sso", idp, second))
	if h.userNamed("outsider").Role != user.RoleRequester || h.userNamed("second").Role != user.RoleRequester {
		t.Fatal("the bootstrap group applied after the first Owner")
	}

	// A seed is applied only when its slug is absent (DEP-064).
	h.config.OIDCSeed[0].DisplayName = "Changed"
	h.reopen()
	row, err := h.core.federation.OIDCProviderBySlug(t.Context(), "sso")
	if err != nil || row.DisplayName != "SSO" || row.ClientSecret != oidcClientSecret {
		t.Fatalf("seeded provider after restart: %v", err)
	}
}
