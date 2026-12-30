package app

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/apikey"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/session"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// sendFrom is send with a chosen client address, for throttle keys.
func (h *identityHarness) sendFrom(peer, method, route, body string, cred credential) *httptest.ResponseRecorder {
	h.t.Helper()
	r := httptest.NewRequest(method, route, strings.NewReader(body))
	r.RemoteAddr = peer + ":50000"
	if method != http.MethodGet {
		r.Header.Set("Origin", identityOrigin)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if cred.cookie != nil {
		r.AddCookie(cred.cookie)
	}
	if cred.header[0] != "" {
		r.Header.Set(cred.header[0], cred.header[1])
	}
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w
}

func (h *identityHarness) createUser(owner *http.Cookie, name, role string) string {
	h.t.Helper()
	w := h.send("POST", "/api/v1/users", fmt.Sprintf(`{"username":%q,"password":%q,"role":%q}`, name, identityPassword, role), cookieCredential(owner))
	h.expect(w, 201, "")
	return decode[struct{ Id string }](h.t, w).Id
}

func (h *identityHarness) user(id string) *ent.User {
	h.t.Helper()
	u, err := h.core.store.Catalog.User.Get(h.t.Context(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	return u
}

// problemShape drops the per-request instance so two problems compare.
func problemShape(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	body := decode[map[string]any](t, w)
	delete(body, "instance")
	raw, _ := json.Marshal(body)
	return fmt.Sprintf("%d %s", w.Code, raw)
}

func TestCreateUserAndUsernameRules(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := h.login()
	id := h.createUser(owner, "Maria", "member")
	member := h.loginAs("Maria")
	if created := h.audit("user.created"); len(created) != 2 || created[1].TargetID != id || created[1].ActorUserID == "" {
		t.Fatalf("user.created rows: %+v", created)
	}
	// Unique after NFKC case folding (IAM-013): fullwidth and upper case collide.
	for _, name := range []string{"MARIA", "Ｍａｒｉａ", "maria"} {
		h.expect(h.send("POST", "/api/v1/users", fmt.Sprintf(`{"username":%q,"password":%q,"role":"viewer"}`, name, identityPassword), cookieCredential(owner)), 409, "conflict")
	}
	for _, body := range []string{
		fmt.Sprintf(`{"username":" padded","password":%q,"role":"viewer"}`, identityPassword),
		fmt.Sprintf(`{"username":"tab\tname","password":%q,"role":"viewer"}`, identityPassword),
		fmt.Sprintf(`{"username":"robot","password":%q,"role":"service"}`, identityPassword),
	} {
		h.expect(h.send("POST", "/api/v1/users", body, cookieCredential(owner)), 422, "validation_failed")
	}
	h.expect(h.send("POST", "/api/v1/users", fmt.Sprintf(`{"username":%q,"password":%q,"role":"viewer"}`, strings.Repeat("a", 65), identityPassword), cookieCredential(owner)), 400, "validation_failed")
	h.expect(h.send("POST", "/api/v1/users", `{"username":"shorty","password":"too short","role":"viewer"}`, cookieCredential(owner)), 400, "validation_failed")
	// 64 characters (not bytes) are allowed.
	h.createUser(owner, strings.Repeat("é", 64), "viewer")

	// A Member lacks user:create; an Admin may create Members but not Admins (IAM-073).
	h.expect(h.send("POST", "/api/v1/users", fmt.Sprintf(`{"username":"x1","password":%q,"role":"viewer"}`, identityPassword), cookieCredential(member)), 403, "forbidden")
	h.createUser(owner, "adele", "admin")
	admin := h.loginAs("adele")
	h.createUser(admin, "mateo", "member")
	for _, role := range []string{"admin", "owner"} {
		h.expect(h.send("POST", "/api/v1/users", fmt.Sprintf(`{"username":"x-%s","password":%q,"role":%q}`, role, identityPassword, role), cookieCredential(admin)), 403, "forbidden")
	}
	if denied := h.audit("user:create"); len(denied) != 3 {
		t.Fatalf("denied user:create rows: %d", len(denied))
	}
	list := decode[struct {
		Items []struct {
			Username string
			Role     string
			Disabled bool
		}
	}](t, h.send("GET", "/api/v1/users", "", cookieCredential(admin)))
	if len(list.Items) != 5 || list.Items[0].Username != "adele" {
		t.Fatalf("users: %+v", list.Items)
	}
	h.expect(h.send("GET", "/api/v1/users", "", cookieCredential(member)), 403, "forbidden")
}

func TestDisableRevokesCredentialsAndBumpsVersion(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := h.login()
	id := h.createUser(owner, "mira", "member")
	member := h.loginAs("mira")
	other := h.loginAs("mira")
	w := h.send("POST", "/api/v1/api-keys", `{"name":"mira key","permissions":["library:read"]}`, cookieCredential(member))
	h.expect(w, 201, "")
	key := decode[struct{ Secret string }](t, w).Secret
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("X-Api-Key", key)), 200, "")
	before := h.user(id).PrincipalVersion

	w = h.send("POST", "/api/v1/users/"+id+"/disable", "", cookieCredential(owner))
	h.expect(w, 200, "")
	if body := decode[struct{ Disabled bool }](t, w); !body.Disabled {
		t.Fatal("response does not show the user disabled")
	}
	u := h.user(id)
	if !u.Disabled || u.PrincipalVersion != before+1 {
		t.Fatalf("user after disable: disabled=%v version=%d (was %d)", u.Disabled, u.PrincipalVersion, before)
	}
	ctx := t.Context()
	if n, _ := h.core.store.Catalog.Session.Query().Where(session.UserIDEQ(id)).Count(ctx); n != 0 {
		t.Fatalf("%d sessions survive", n)
	}
	if n, _ := h.core.store.Catalog.APIKey.Query().Where(apikey.UserIDEQ(id), apikey.RevokedAtIsNil()).Count(ctx); n != 0 {
		t.Fatalf("%d API keys survive", n)
	}
	for _, c := range []*http.Cookie{member, other} {
		h.expect(h.send("GET", "/api/v1/items", "", cookieCredential(c)), 401, "unauthenticated")
	}
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("X-Api-Key", key)), 401, "credential_revoked")
	disabledLogin := h.send("POST", "/api/v1/auth/login", loginBody("mira", identityPassword), credential{})
	wrongLogin := h.send("POST", "/api/v1/auth/login", loginBody("fixture-owner", "wrong password!"), credential{})
	if problemShape(t, disabledLogin) != problemShape(t, wrongLogin) {
		t.Fatalf("disabled sign-in differs from a wrong password: %s vs %s", disabledLogin.Body, wrongLogin.Body)
	}
	rows := h.audit("user.disabled")
	if len(rows) != 1 || rows[0].TargetID != id {
		t.Fatalf("user.disabled rows: %+v", rows)
	}
	revoked, _ := rows[0].Diff["revoked"].(map[string]any)
	if revoked["sessions"] != float64(2) || revoked["apiKeys"] != float64(1) {
		t.Fatalf("disable diff: %+v", rows[0].Diff)
	}
	changed, err := h.core.store.Catalog.Event.Query().Where(event.TypeEQ("principal.changed")).All(ctx)
	if err != nil || len(changed) != 1 {
		t.Fatalf("principal.changed events: %v (%v)", changed, err)
	}
	var payload map[string]any
	if err := json.Unmarshal(changed[0].Data, &payload); err != nil || payload["userId"] != id ||
		payload["principalVersion"] != float64(before+1) || len(payload) != 3 {
		t.Fatalf("principal.changed payload: %s", changed[0].Data)
	}
	// Disabling again changes nothing.
	h.expect(h.send("POST", "/api/v1/users/"+id+"/disable", "", cookieCredential(owner)), 200, "")
	if h.user(id).PrincipalVersion != before+1 || len(h.audit("user.disabled")) != 1 {
		t.Fatal("repeated disable changed the user")
	}

	// Enabling allows sign-in again; the revoked key stays revoked.
	h.expect(h.send("POST", "/api/v1/users/"+id+"/enable", "", cookieCredential(owner)), 200, "")
	h.loginAs("mira")
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("X-Api-Key", key)), 401, "credential_revoked")
	if len(h.audit("user.enabled")) != 1 {
		t.Fatal("enable was not audited")
	}

	// Self-disable is refused; an Admin may not disable or enable an Owner.
	ownerID := h.user(id).CreatedBy
	h.expect(h.send("POST", "/api/v1/users/"+ownerID+"/disable", "", cookieCredential(owner)), 422, "validation_failed")
	h.createUser(owner, "adele", "admin")
	admin := h.loginAs("adele")
	h.expect(h.send("POST", "/api/v1/users/"+ownerID+"/disable", "", cookieCredential(admin)), 403, "forbidden")
	h.expect(h.send("POST", "/api/v1/users/"+ownerID+"/enable", "", cookieCredential(admin)), 403, "forbidden")
	h.expect(h.send("POST", "/api/v1/users/"+id+"/disable", "", cookieCredential(admin)), 200, "")
	if denied := h.audit("user:update"); len(denied) != 2 {
		t.Fatalf("denied user:update rows: %d", len(denied))
	}
	h.expect(h.send("POST", "/api/v1/users/01937000-0000-7000-8000-000000000000/disable", "", cookieCredential(owner)), 404, "not_found")
}

// TestConcurrentOwnerRemovalsKeepAnOwner races two removals of the last two
// Owners (IAM-014). Whatever the order, at least one enabled Owner remains
// and the two requests do not both succeed.
func TestConcurrentOwnerRemovalsKeepAnOwner(t *testing.T) {
	h := openIdentityApp(t, nil)
	ownerCookie := h.login()
	firstID := h.user(h.createUser(ownerCookie, "placeholder", "viewer")).CreatedBy
	secondID := h.createUser(ownerCookie, "second-owner", "owner")
	enabledOwners := func() int {
		n, err := h.core.store.Catalog.User.Query().Where(user.RoleEQ(user.RoleOwner), user.DisabledEQ(false)).Count(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	race := func(a, b func() *httptest.ResponseRecorder) (int, int) {
		var wg sync.WaitGroup
		start := make(chan struct{})
		var ra, rb *httptest.ResponseRecorder
		wg.Add(2)
		go func() { defer wg.Done(); <-start; ra = a() }()
		go func() { defer wg.Done(); <-start; rb = b() }()
		close(start)
		wg.Wait()
		return ra.Code, rb.Code
	}
	for round := range 3 {
		first, second := h.login(), h.loginAs("second-owner")
		a, b := race(
			func() *httptest.ResponseRecorder {
				return h.send("POST", "/api/v1/users/"+secondID+"/disable", "", cookieCredential(first))
			},
			func() *httptest.ResponseRecorder {
				return h.send("POST", "/api/v1/users/"+firstID+"/disable", "", cookieCredential(second))
			},
		)
		loser := max(a, b)
		if (a == 200) == (b == 200) || !slices.Contains([]int{401, 409}, loser) {
			t.Fatalf("round %d: mutual disable returned %d and %d", round, a, b)
		}
		if n := enabledOwners(); n != 1 {
			t.Fatalf("round %d: %d enabled Owners", round, n)
		}
		// The survivor re-enables the other for the next round.
		survivor, other := first, secondID
		if b == 200 {
			survivor, other = second, firstID
		}
		h.expect(h.send("POST", "/api/v1/users/"+other+"/enable", "", cookieCredential(survivor)), 200, "")
	}

	// Demoting yourself races disabling the other Owner from the same session.
	first := h.login()
	a, b := race(
		func() *httptest.ResponseRecorder {
			return h.send("PUT", "/api/v1/users/"+firstID+"/role", `{"role":"admin"}`, cookieCredential(first))
		},
		func() *httptest.ResponseRecorder {
			return h.send("POST", "/api/v1/users/"+secondID+"/disable", "", cookieCredential(first))
		},
	)
	switch {
	case a == 200 && b == 403: // demoted first: an Admin may not disable an Owner
	case a == 409 && b == 200: // disabled first: the demotion would remove the last Owner
	default:
		t.Fatalf("demote/disable race returned %d and %d", a, b)
	}
	if n := enabledOwners(); n != 1 {
		t.Fatalf("%d enabled Owners after the race", n)
	}
}

func TestSessionAuthenticationDuringOwnerDemotion(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			h := openIdentityApp(t, func(config *Config) {
				if engine == "postgres" {
					config.Database = store.PostgreSQL(storetest.PostgresDSN(t))
				}
			})
			owner := h.login()
			secondID := h.createUser(owner, "second-owner", "owner")
			firstID := h.user(secondID).CreatedBy

			// Commit the self-demotion just before the disable request queries the
			// actor. Separate reads would already hold the old session version.
			type disableRequestKey struct{}
			demoted := false
			h.core.store.Catalog.User.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
				return ent.QuerierFunc(func(ctx context.Context, query ent.Query) (ent.Value, error) {
					if ctx.Value(disableRequestKey{}) != nil && !demoted {
						h.expect(h.send("PUT", "/api/v1/users/"+firstID+"/role", `{"role":"admin"}`, cookieCredential(owner)), 200, "")
						demoted = true
					}
					return next.Query(ctx, query)
				})
			}))
			r := h.request("POST", "/api/v1/users/"+secondID+"/disable", "", cookieCredential(owner))
			w := httptest.NewRecorder()
			h.handler.ServeHTTP(w, r.WithContext(context.WithValue(t.Context(), disableRequestKey{}, true)))

			h.expect(w, 403, "forbidden")
			if !demoted || h.user(firstID).Role != user.RoleAdmin {
				t.Fatal("the first Owner was not demoted")
			}
			if survivor := h.user(secondID); survivor.Disabled || survivor.Role != user.RoleOwner {
				t.Fatal("the other Owner did not remain enabled")
			}
			h.expect(h.send("GET", "/api/v1/auth/me", "", cookieCredential(owner)), 200, "")
		})
	}
}

func TestPasswordChanges(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := h.login()
	id := h.createUser(owner, "pia", "member")
	mine := h.loginAs("pia")
	elsewhere := h.loginAs("pia")
	w := h.send("POST", "/api/v1/api-keys", `{"name":"pia key","permissions":["library:read"]}`, cookieCredential(mine))
	h.expect(w, 201, "")
	key := decode[struct{ Secret string }](t, w).Secret
	before := h.user(id).PrincipalVersion
	const replacement = "a brand new passphrase"

	// The current password is required.
	h.expect(h.send("POST", "/api/v1/auth/password", fmt.Sprintf(`{"currentPassword":"not it at all","newPassword":%q}`, replacement), cookieCredential(mine)), 422, "validation_failed")
	h.expect(h.send("POST", "/api/v1/auth/password", fmt.Sprintf(`{"currentPassword":%q,"newPassword":"short"}`, identityPassword), cookieCredential(mine)), 400, "validation_failed")
	h.expect(h.send("POST", "/api/v1/auth/password", fmt.Sprintf(`{"currentPassword":%q,"newPassword":%q}`, identityPassword, replacement), keyCredential("X-Api-Key", key)), 403, "forbidden")
	h.expect(h.send("POST", "/api/v1/auth/password", fmt.Sprintf(`{"currentPassword":%q,"newPassword":%q}`, identityPassword, replacement), cookieCredential(mine)), 204, "")
	if h.user(id).PrincipalVersion != before+1 {
		t.Fatal("password change did not bump principal_version")
	}
	h.expect(h.send("GET", "/api/v1/items", "", cookieCredential(mine)), 200, "")
	h.expect(h.send("GET", "/api/v1/items", "", cookieCredential(elsewhere)), 401, "unauthenticated")
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("X-Api-Key", key)), 401, "credential_revoked")
	h.expect(h.send("POST", "/api/v1/auth/login", loginBody("pia", identityPassword), credential{}), 401, "invalid_credentials")
	h.expect(h.send("POST", "/api/v1/auth/login", loginBody("pia", replacement), credential{}), 204, "")
	changed := h.audit("auth.password.changed")
	if len(changed) != 2 || changed[0].Outcome != "denied" || changed[1].Outcome != "ok" {
		t.Fatalf("auth.password.changed rows: %+v", changed)
	}

	// Another user's password needs user:update; it signs out all their sessions.
	h.expect(h.send("PUT", "/api/v1/users/"+id+"/password", `{"password":"set by the owner"}`, cookieCredential(mine)), 403, "forbidden")
	h.expect(h.send("PUT", "/api/v1/users/"+id+"/password", `{"password":"set by the owner"}`, cookieCredential(owner)), 204, "")
	h.expect(h.send("GET", "/api/v1/items", "", cookieCredential(mine)), 401, "unauthenticated")
	h.expect(h.send("POST", "/api/v1/auth/login", loginBody("pia", "set by the owner"), credential{}), 204, "")
	if h.user(id).PrincipalVersion != before+2 || len(h.audit("auth.password.reset")) != 1 {
		t.Fatal("password reset did not bump principal_version or was not audited")
	}
	ownerID := h.user(id).CreatedBy
	h.expect(h.send("PUT", "/api/v1/users/"+ownerID+"/password", `{"password":"set by the owner"}`, cookieCredential(owner)), 422, "validation_failed")
	h.createUser(owner, "adele", "admin")
	admin := h.loginAs("adele")
	h.expect(h.send("PUT", "/api/v1/users/"+ownerID+"/password", `{"password":"an admin's attempt"}`, cookieCredential(admin)), 403, "forbidden")
	h.expect(h.send("PUT", "/api/v1/users/"+id+"/password", `{"password":"an admin's choice"}`, cookieCredential(admin)), 204, "")

	// Wrong current passwords are throttled like sign-ins (IAM-058).
	fresh := h.loginAs("adele")
	for range throttleUserThreshold {
		h.expect(h.send("POST", "/api/v1/auth/password", `{"currentPassword":"guess guess","newPassword":"whatever you say"}`, cookieCredential(fresh)), 422, "validation_failed")
	}
	w = h.send("POST", "/api/v1/auth/password", fmt.Sprintf(`{"currentPassword":%q,"newPassword":"whatever you say"}`, identityPassword), cookieCredential(fresh))
	h.expect(w, 429, "login_throttled")
	if w.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After %q", w.Header().Get("Retry-After"))
	}
}

func TestLoginThrottleIsDatabaseBacked(t *testing.T) {
	h := openIdentityApp(t, nil)
	login := func(peer, name, password string) *httptest.ResponseRecorder {
		return h.sendFrom(peer, "POST", "/api/v1/auth/login", loginBody(name, password), credential{})
	}
	owner := h.login()
	h.createUser(owner, "tess", "member")

	// Five failures for (IP, user) and user, then a delay doubling from 1 s.
	for range throttleUserThreshold {
		h.expect(login("10.0.0.1", "tess", "wrong password"), 401, "invalid_credentials")
	}
	w := login("10.0.0.1", "tess", identityPassword)
	h.expect(w, 429, "login_throttled")
	if w.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After %q", w.Header().Get("Retry-After"))
	}
	// The username key applies from any address.
	h.expect(login("10.0.0.2", "tess", identityPassword), 429, "login_throttled")
	h.advance(time.Second)
	h.expect(login("10.0.0.1", "tess", "wrong password"), 401, "invalid_credentials")
	if w := login("10.0.0.1", "tess", identityPassword); w.Code != 429 || w.Header().Get("Retry-After") != "2" {
		t.Fatalf("sixth failure: %d Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}

	// Counters survive a restart.
	h.reopen()
	h.expect(login("10.0.0.1", "tess", identityPassword), 429, "login_throttled")
	h.advance(2 * time.Second)
	h.expect(login("10.0.0.1", "tess", identityPassword), 204, "")
	// A full sign-in clears the username keys.
	for range throttleUserThreshold - 1 {
		h.expect(login("10.0.0.1", "tess", "wrong password"), 401, "invalid_credentials")
	}
	h.expect(login("10.0.0.1", "tess", identityPassword), 204, "")

	// An unknown user is throttled like a known one, with identical responses (IAM-059).
	for range throttleUserThreshold {
		h.expect(login("10.0.1.1", "nobody-here", "wrong password"), 401, "invalid_credentials")
	}
	unknown := login("10.0.1.1", "nobody-here", "wrong password")
	h.createUser(owner, "known", "member")
	for range throttleUserThreshold {
		h.expect(login("10.0.1.3", "known", "wrong password"), 401, "invalid_credentials")
	}
	known := login("10.0.1.3", "known", "wrong password")
	if problemShape(t, unknown) != problemShape(t, known) || unknown.Header().Get("Retry-After") != known.Header().Get("Retry-After") {
		t.Fatalf("throttled responses differ: %s / %s", unknown.Body, known.Body)
	}

	// Unknown suspicious names count three times; an existing user with such a name does not.
	h.expect(login("10.0.2.1", "Admin", "x"), 401, "invalid_credentials")
	h.expect(login("10.0.2.1", "admin", "x"), 401, "invalid_credentials")
	h.expect(login("10.0.2.1", "ADMIN", "x"), 429, "login_throttled")
	h.createUser(owner, "root", "viewer")
	for range throttleUserThreshold - 1 {
		h.expect(login("10.0.2.2", "root", "x"), 401, "invalid_credentials")
	}
	h.expect(login("10.0.2.2", "root", identityPassword), 204, "")

	// Thirty failures from one address block it for 15 minutes, whatever the
	// name. The first 29 are counted directly to keep the test fast.
	for i := range throttleIPThreshold - 1 {
		if err := h.core.store.Transact(t.Context(), func(tx *store.Tx) error {
			return identity.ThrottleFail(t.Context(), tx.Catalog, identity.ThrottleKeys("10.0.3.1", fmt.Sprintf("spray-%d", i)), 1, h.core.clock().UTC())
		}); err != nil {
			t.Fatal(err)
		}
	}
	h.expect(login("10.0.3.1", "spray-last", "x"), 401, "invalid_credentials")
	w = login("10.0.3.1", "fixture-owner", identityPassword)
	h.expect(w, 429, "login_throttled")
	if w.Header().Get("Retry-After") != "900" {
		t.Fatalf("IP block Retry-After %q", w.Header().Get("Retry-After"))
	}
	h.expect(login("10.0.3.2", "fixture-owner", identityPassword), 204, "")

	// Decay: once the window and the block end, counting starts again.
	h.advance(throttleWindow)
	h.expect(login("10.0.3.1", "fixture-owner", identityPassword), 204, "")
	h.expect(login("10.0.1.1", "nobody-here", "wrong password"), 401, "invalid_credentials")
	deleted, err := h.core.credentials.PruneLoginThrottles(t.Context(), h.core.clock().Add(throttleWindow+time.Second))
	if err != nil || deleted == 0 {
		t.Fatalf("prune deleted %d (%v)", deleted, err)
	}
	if left, _ := h.core.store.Catalog.LoginThrottle.Query().Count(t.Context()); left != 0 {
		t.Fatalf("%d throttle rows survive the prune", left)
	}
}

func TestTOTPCodeChecksAreThrottled(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := h.login()
	h.expect(h.send("POST", "/api/v1/auth/totp/enrolment", "", cookieCredential(owner)), 201, "")
	for range throttleUserThreshold {
		h.expect(h.send("POST", "/api/v1/auth/totp/enrolment/confirm", `{"code":"000000"}`, cookieCredential(owner)), 422, "validation_failed")
	}
	h.expect(h.send("POST", "/api/v1/auth/totp/enrolment/confirm", `{"code":"000000"}`, cookieCredential(owner)), 429, "login_throttled")
	// The same counters gate password sign-in for that user.
	h.expect(h.send("POST", "/api/v1/auth/login", loginBody("fixture-owner", identityPassword), credential{}), 429, "login_throttled")
}

// TestLoginTimingParity compares unknown users with wrong passwords
// (IAM-059). Samples alternate, use fresh names and addresses so the throttle
// never answers, and are compared by median.
func TestLoginTimingParity(t *testing.T) {
	if testing.Short() {
		t.Skip("timing comparison")
	}
	h := openIdentityApp(t, nil)
	owner := h.login()
	const samples = 5
	for i := range samples {
		h.createUser(owner, fmt.Sprintf("timed-%d", i), "viewer")
	}
	measure := func(peer, name string) time.Duration {
		start := time.Now()
		h.expect(h.sendFrom(peer, "POST", "/api/v1/auth/login", loginBody(name, "definitely wrong"), credential{}), 401, "invalid_credentials")
		return time.Since(start)
	}
	var unknown, wrong []time.Duration
	measure("10.9.0.1", "warm-up")
	for i := range samples {
		unknown = append(unknown, measure(fmt.Sprintf("10.9.1.%d", i), fmt.Sprintf("absent-%d", i)))
		wrong = append(wrong, measure(fmt.Sprintf("10.9.2.%d", i), fmt.Sprintf("timed-%d", i)))
	}
	median := func(values []time.Duration) time.Duration {
		sorted := slices.Clone(values)
		sort.Slice(sorted, func(a, b int) bool { return sorted[a] < sorted[b] })
		return sorted[len(sorted)/2]
	}
	mu, mw := median(unknown), median(wrong)
	diff := mu - mw
	if diff < 0 {
		diff = -diff
	}
	t.Logf("median unknown user %v, wrong password %v (difference %v)", mu, mw, diff)
	// Both verify one argon2id hash with the same parameters; the tolerance
	// absorbs scheduler noise, not a skipped hash (which would be ~100%).
	if diff > max(mu, mw)/4 {
		t.Fatalf("timing differs: unknown %v, wrong password %v", unknown, wrong)
	}
}

// TestPrincipalChangedClosesStreams opens a real event stream for a user,
// disables the user and expects `principal.changed` followed by the end of
// the stream well before the 15-second heartbeat.
func TestPrincipalChangedClosesStreams(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := h.login()
	id := h.createUser(owner, "streamer", "viewer")
	member := h.loginAs("streamer")
	lines := openEventStream(t, h.handler, member)
	started := time.Now()
	h.expect(h.send("POST", "/api/v1/users/"+id+"/disable", "", cookieCredential(owner)), 200, "")
	expectStreamClosedByPrincipalChanged(t, lines, id, started)
}

// openEventStream opens /api/v1/events with the session cookie on a real
// server and returns its lines once the opening frame has arrived, so the
// stream's cursor predates any later change. The channel closes when the
// stream ends.
func openEventStream(t *testing.T, handler http.Handler, cookie *http.Cookie) <-chan string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	request, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+"/api/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(cookie)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { response.Body.Close() })
	if response.StatusCode != 200 {
		t.Fatalf("stream status %d", response.StatusCode)
	}
	lines := make(chan string)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(response.Body)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	if line := <-lines; !strings.HasPrefix(line, "retry:") {
		t.Fatalf("first line %q", line)
	}
	return lines
}

// expectStreamClosedByPrincipalChanged waits for the stream to deliver
// `principal.changed` for user id and end within 5 seconds of started.
func expectStreamClosedByPrincipalChanged(t *testing.T, lines <-chan string, id string, started time.Time) {
	t.Helper()
	var got []string
	timeout := time.After(10 * time.Second)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				joined := strings.Join(got, "\n")
				if !strings.Contains(joined, "event: principal.changed") || !strings.Contains(joined, `"userId":"`+id+`"`) {
					t.Fatalf("stream ended without principal.changed:\n%s", joined)
				}
				if elapsed := time.Since(started); elapsed > 5*time.Second {
					t.Fatalf("stream closed after %v", elapsed)
				}
				return
			}
			got = append(got, line)
		case <-timeout:
			t.Fatalf("stream still open after 10 s:\n%s", strings.Join(got, "\n"))
		}
	}
}

func TestAuditTargetFilter(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := h.login()
	id := h.createUser(owner, "target-user", "viewer")
	h.createUser(owner, "bystander", "viewer")
	h.expect(h.send("POST", "/api/v1/users/"+id+"/disable", "", cookieCredential(owner)), 200, "")
	page := decode[struct {
		Items []struct {
			Action string
			Target struct{ Id string }
		}
		NextCursor *string
	}](t, h.send("GET", "/api/v1/audit-events?limit=1&target="+id, "", cookieCredential(owner)))
	if len(page.Items) != 1 || page.Items[0].Action != "user.disabled" || page.NextCursor == nil {
		t.Fatalf("first page: %+v", page)
	}
	h.expect(h.send("GET", "/api/v1/audit-events?limit=1&cursor="+*page.NextCursor, "", cookieCredential(owner)), 400, "cursor_mismatch")
	next := decode[struct {
		Items []struct {
			Action string
			Target struct{ Id string }
		}
	}](t, h.send("GET", "/api/v1/audit-events?limit=5&target="+id+"&cursor="+*page.NextCursor, "", cookieCredential(owner)))
	if len(next.Items) != 1 || next.Items[0].Action != "user.created" || next.Items[0].Target.Id != id {
		t.Fatalf("second page: %+v", next)
	}
}
