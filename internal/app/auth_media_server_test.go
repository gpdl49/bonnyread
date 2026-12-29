package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	identityservice "github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/identity/mediaserver/mediaservertest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/session"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

const fixtureMachine = "fixture-plex-machine"

func mediaServerJSON(t *testing.T, fields map[string]any) string {
	t.Helper()
	return string(mustJSON(t, fields))
}

func plexSignInBody(token string) string { return `{"plexToken":"` + token + `"}` }

func passwordSignInBody(username, password string) string {
	data, _ := json.Marshal(map[string]string{"username": username, "password": password})
	return string(data)
}

func sessionCookieOf(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == "bonnyread_session" && c.Value != "" {
			return c
		}
	}
	t.Fatalf("no session cookie: %d %s", w.Code, w.Body)
	return nil
}

// mediaSignIn posts a sign-in and expects 204 with a session cookie.
func (h *identityHarness) mediaSignIn(serverID, body string) *http.Cookie {
	h.t.Helper()
	w := h.send("POST", "/api/v1/auth/media-server/"+serverID, body, credential{})
	h.expect(w, 204, "")
	c := sessionCookieOf(h.t, w)
	h.expect(h.send("GET", "/api/v1/auth/me", "", cookieCredential(c)), 200, "")
	return c
}

func (h *identityHarness) createMediaServer(owner *http.Cookie, fields map[string]any) string {
	h.t.Helper()
	w := h.send("POST", "/api/v1/media-servers", mediaServerJSON(h.t, fields), cookieCredential(owner))
	h.expect(w, 201, "")
	return decode[struct{ Id string }](h.t, w).Id
}

func (h *identityHarness) lastAudit(action string) *ent.AuditEvent {
	h.t.Helper()
	rows := h.audit(action)
	if len(rows) == 0 {
		h.t.Fatalf("no %s audit", action)
	}
	return rows[len(rows)-1]
}

func (h *identityHarness) mediaIdentity(provider, subject string) *ent.Identity {
	h.t.Helper()
	ident, err := h.core.store.Catalog.Identity.Query().Where(identity.ProviderEQ(provider), identity.SubjectEQ(subject)).Only(h.t.Context())
	if err != nil {
		h.t.Fatalf("identity %s/%s: %v", provider, subject, err)
	}
	return ident
}

// TestMediaServerSignInPlex covers F3 and IAM-040–IAM-043 for Plex against
// the fixture plex.tv: owner, home and shared access, the three policies,
// the default assignment and its source, lost access, administration and
// the sign-in page metadata.
func TestMediaServerSignInPlex(t *testing.T) {
	checkPlatformEngines(t, testMediaServerSignInPlex)
}

func testMediaServerSignInPlex(t *testing.T, database store.DatabaseConfig) {
	plex := mediaservertest.NewPlexTV(fixtureMachine)
	t.Cleanup(plex.Server.Close)
	h := openIdentityApp(t, func(c *Config) { c.Database, c.PlexTVOrigin = database, plex.URL() })
	h.rotatePeers = true
	ctx := t.Context()
	owner := h.login()
	plex.SetAccount("owner-token", mediaservertest.PlexAccount{ID: 1001, Username: "fixture-owner",
		Resources: []mediaservertest.PlexResource{mediaservertest.Owner(fixtureMachine)}})
	plex.SetAccount("home-token", mediaservertest.PlexAccount{ID: 1002, Username: "kid",
		Resources: []mediaservertest.PlexResource{mediaservertest.Home(fixtureMachine)}})
	plex.SetAccount("shared-token", mediaservertest.PlexAccount{ID: 1003, Username: "friend",
		Resources: []mediaservertest.PlexResource{mediaservertest.Owner("elsewhere"), mediaservertest.Shared(fixtureMachine)}})
	plex.SetAccount("stranger-token", mediaservertest.PlexAccount{ID: 1004, Username: "stranger",
		Resources: []mediaservertest.PlexResource{mediaservertest.Owner("elsewhere")}})

	// Administration is Owner-only; the default role is never Owner or
	// Service (IAM-040, IAM-073).
	base := map[string]any{"kind": "plex", "name": "Home Plex", "url": plex.URL()}
	h.expect(h.send("POST", "/api/v1/media-servers", mediaServerJSON(t, map[string]any{"kind": "plex", "name": "x", "url": plex.URL(),
		"defaultRole": "owner"}), cookieCredential(owner)), 400, "")
	h.expect(h.send("POST", "/api/v1/media-servers", mediaServerJSON(t, map[string]any{"kind": "plex", "name": "x",
		"url": "ftp://plex"}), cookieCredential(owner)), 422, "validation_failed")
	admin := h.addUser("ms-admin", user.RoleAdmin)
	adminSession := h.loginAs(admin.Username)
	h.expect(h.send("POST", "/api/v1/media-servers", mediaServerJSON(t, base), cookieCredential(adminSession)), 403, "forbidden")
	// The machine identifier is read from <url>/identity when omitted.
	id := h.createMediaServer(owner, base)
	w := h.send("GET", "/api/v1/media-servers", "", cookieCredential(adminSession))
	h.expect(w, 200, "")
	listed := decode[struct {
		Items []struct {
			Id, MachineIdentifier, SignInPolicy, DefaultRole string
			DefaultScope                                     struct{ Kinds []string }
		}
	}](t, w).Items
	if len(listed) != 1 || listed[0].Id != id || listed[0].MachineIdentifier != fixtureMachine || listed[0].SignInPolicy != "off" ||
		listed[0].DefaultRole != "requester" || len(listed[0].DefaultScope.Kinds) != 0 {
		t.Fatalf("listed %+v", listed)
	}
	if len(h.audit("auth_settings.media_server_created")) != 1 {
		t.Fatal("creation was not audited")
	}

	// Policy off: 404 and not offered on the sign-in page.
	h.expect(h.send("POST", "/api/v1/auth/media-server/"+id, plexSignInBody("home-token"), credential{}), 404, "not_found")
	h.expect(h.send("POST", "/api/v1/auth/media-server/"+uuid.NewString(), plexSignInBody("home-token"), credential{}), 404, "not_found")
	type meta struct {
		SignInMethods []string
		MediaServers  []struct{ Id, Name, Kind string }
	}
	if m := decode[meta](t, h.send("GET", "/api/v1/meta", "", credential{})); slices.Contains(m.SignInMethods, "media_server") || len(m.MediaServers) != 0 {
		t.Fatalf("meta with policy off %+v", m)
	}
	replace := func(fields map[string]any) {
		t.Helper()
		body := map[string]any{"machineIdentifier": fixtureMachine}
		for k, v := range base {
			body[k] = v
		}
		for k, v := range fields {
			body[k] = v
		}
		h.expect(h.send("PUT", "/api/v1/media-servers/"+id, mediaServerJSON(t, body), cookieCredential(owner)), 200, "")
	}

	// existing_users: an account without an identity is not provisioned.
	replace(map[string]any{"signInPolicy": "existing_users"})
	if m := decode[meta](t, h.send("GET", "/api/v1/meta", "", credential{})); !slices.Contains(m.SignInMethods, "media_server") ||
		len(m.MediaServers) != 1 || m.MediaServers[0].Id != id || m.MediaServers[0].Kind != "plex" || m.MediaServers[0].Name != "Home Plex" {
		t.Fatalf("meta %+v", m)
	}
	h.expect(h.send("POST", "/api/v1/auth/media-server/"+id, plexSignInBody("home-token"), credential{}), 403, "not_provisioned")
	if last := h.lastAudit("auth.login"); last.Outcome != auditevent.OutcomeDenied || last.Diff["method"] != "media_server" || last.Diff["reason"] != "not_provisioned" {
		t.Fatalf("denial audit %+v", last.Diff)
	}
	if n, _ := h.core.store.Catalog.User.Query().Where(user.UsernameFoldedEQ("kid")).Count(ctx); n != 0 {
		t.Fatal("existing_users provisioned a user")
	}

	// anyone_with_access: one media_server_default assignment from the
	// default role and scope (IAM-043), for home, shared and owner access.
	replace(map[string]any{"signInPolicy": "anyone_with_access", "defaultScope": map[string]any{"kinds": []string{"movie"}}})
	kidSession := h.mediaSignIn(id, plexSignInBody("home-token"))
	kid := h.userNamed("kid")
	if kid.Role != user.RoleRequester || kid.PasswordHash != "" || kid.Kind != user.KindHuman {
		t.Fatalf("kid: %+v", kid)
	}
	rows := h.assignmentsOf(kid)
	if len(rows) != 1 || rows[0].Source != roleassignment.SourceMediaServerDefault || rows[0].Role != roleassignment.RoleRequester ||
		!slices.Equal(rows[0].Kinds, []string{"movie"}) {
		t.Fatalf("kid assignments %+v", rows)
	}
	kidIdentity := h.mediaIdentity("plex", "1002")
	if kidIdentity.UserID != kid.ID || kidIdentity.MediaServerID != id || kidIdentity.Disabled || kidIdentity.Claims["access"] != "home" {
		t.Fatalf("kid identity %+v", kidIdentity)
	}
	if last := h.lastAudit("auth.login"); last.Outcome != auditevent.OutcomeOk || last.Diff["method"] != "media_server" {
		t.Fatalf("login audit %+v", last.Diff)
	}
	if n, _ := h.core.store.Catalog.Session.Query().Where(session.UserIDEQ(kid.ID), session.IdentityIDEQ(kidIdentity.ID)).Count(ctx); n != 1 {
		t.Fatalf("%d sessions record the issuing identity", n)
	}
	h.mediaSignIn(id, plexSignInBody("shared-token"))
	if h.mediaIdentity("plex", "1003").Claims["access"] != "shared" {
		t.Fatal("shared access was not recorded")
	}
	// A taken username gets a suffix instead of linking (IAM-011).
	h.mediaSignIn(id, plexSignInBody("owner-token"))
	if clash := h.userNamed("fixture-owner-2"); clash.Role != user.RoleRequester {
		t.Fatalf("clash user %+v", clash)
	}
	if len(h.mediaIdentityRows(h.userNamed("fixture-owner").ID)) != 0 {
		t.Fatal("the clashing account was linked to the Owner")
	}

	// Changing the default affects only users created later (IAM-043).
	replace(map[string]any{"signInPolicy": "anyone_with_access", "defaultRole": "viewer"})
	if rows := h.assignmentsOf(h.userNamed("kid")); len(rows) != 1 || rows[0].Role != roleassignment.RoleRequester {
		t.Fatalf("kid assignments after a default change %+v", rows)
	}
	plex.SetAccount("late-token", mediaservertest.PlexAccount{ID: 1005, Username: "late", Resources: []mediaservertest.PlexResource{mediaservertest.Shared(fixtureMachine)}})
	h.mediaSignIn(id, plexSignInBody("late-token"))
	if rows := h.assignmentsOf(h.userNamed("late")); len(rows) != 1 || rows[0].Role != roleassignment.RoleViewer || len(rows[0].Kinds) != 0 {
		t.Fatalf("late assignments %+v", rows)
	}

	// An account without access is refused and counted; no identity exists.
	h.expect(h.send("POST", "/api/v1/auth/media-server/"+id, plexSignInBody("stranger-token"), credential{}), 403, "no_server_access")
	h.expect(h.send("POST", "/api/v1/auth/media-server/"+id, plexSignInBody("forged-token"), credential{}), 401, "invalid_credentials")
	if last := h.lastAudit("auth.login"); last.Outcome != auditevent.OutcomeDenied || last.Diff["reason"] != "invalid_credentials" {
		t.Fatalf("invalid token audit %+v", last.Diff)
	}

	// Losing access (IAM-042): the next sign-in disables the identity,
	// revokes the sessions it issued and bumps principal_version.
	kidSecond := h.mediaSignIn(id, plexSignInBody("home-token"))
	// A session the identity did not issue (for example a password or
	// another identity's) survives.
	var other httpapi.LoginSession
	kidRow := h.userNamed("kid")
	if err := h.core.auditTransact(ctx, func(tx *store.Tx, log *identityservice.AuditSink) error {
		var err error
		other, err = startSession(ctx, tx.Catalog, log, kidRow, "password")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	version := h.userNamed("kid").PrincipalVersion
	plex.SetAccount("home-token", mediaservertest.PlexAccount{ID: 1002, Username: "kid"})
	h.expect(h.send("POST", "/api/v1/auth/media-server/"+id, plexSignInBody("home-token"), credential{}), 403, "no_server_access")
	if ident := h.mediaIdentity("plex", "1002"); !ident.Disabled {
		t.Fatal("the identity was not disabled")
	}
	for _, c := range []*http.Cookie{kidSession, kidSecond} {
		h.expect(h.send("GET", "/api/v1/auth/me", "", cookieCredential(c)), 401, "")
	}
	if h.userNamed("kid").PrincipalVersion <= version {
		t.Fatal("losing access did not bump principal_version")
	}
	h.expect(h.send("GET", "/api/v1/auth/me", "", cookieCredential(&http.Cookie{Name: "bonnyread_session", Value: other.Token})), 200, "")
	if last := h.lastAudit("identity.disabled"); last.Diff["reason"] != "access_lost" {
		t.Fatalf("identity.disabled audit %+v", last.Diff)
	}
	// Regaining access restores the identity.
	plex.SetAccount("home-token", mediaservertest.PlexAccount{ID: 1002, Username: "kid", Resources: []mediaservertest.PlexResource{mediaservertest.Home(fixtureMachine)}})
	h.mediaSignIn(id, plexSignInBody("home-token"))
	if h.mediaIdentity("plex", "1002").Disabled || len(h.audit("identity.enabled")) != 1 {
		t.Fatal("regaining access did not restore the identity")
	}

	// A disabled user is refused.
	h.expect(h.send("POST", "/api/v1/users/"+h.userNamed("friend").ID+"/disable", "", cookieCredential(owner)), 200, "")
	h.expect(h.send("POST", "/api/v1/auth/media-server/"+id, plexSignInBody("shared-token"), credential{}), 403, "account_disabled")

	// plex.tv being down is 503, not a denial.
	plex.SetDown(true)
	h.expect(h.send("POST", "/api/v1/auth/media-server/"+id, plexSignInBody("home-token"), credential{}), 503, "provider_unavailable")
	plex.SetDown(false)
	if plex.QueryTokens != 0 {
		t.Fatal("a Plex token was sent in a query string")
	}

	// Deleting the server removes its identities and their sessions; users
	// and assignments stay.
	kidSession = h.mediaSignIn(id, plexSignInBody("home-token"))
	h.expect(h.send("DELETE", "/api/v1/media-servers/"+id, "", cookieCredential(owner)), 204, "")
	if n, _ := h.core.store.Catalog.Identity.Query().Where(identity.MediaServerIDEQ(id)).Count(ctx); n != 0 {
		t.Fatalf("%d identities remain", n)
	}
	h.expect(h.send("GET", "/api/v1/auth/me", "", cookieCredential(kidSession)), 401, "")
	if rows := h.assignmentsOf(h.userNamed("kid")); len(rows) != 1 {
		t.Fatalf("kid assignments after delete %+v", rows)
	}
	h.expect(h.send("POST", "/api/v1/auth/media-server/"+id, plexSignInBody("home-token"), credential{}), 404, "not_found")
}

func (h *identityHarness) mediaIdentityRows(userID string) []*ent.Identity {
	h.t.Helper()
	rows, err := h.core.store.Catalog.Identity.Query().Where(identity.UserIDEQ(userID)).All(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

// TestMediaServerSignInJellyfinEmby covers password sign-in against fixture
// Jellyfin and Emby servers (IAM-041), the IP limiter and audit (IAM-058),
// linking (IAM-011) and the service-account exclusion (IAM-010).
func TestMediaServerSignInJellyfinEmby(t *testing.T) {
	checkPlatformEngines(t, testMediaServerSignInJellyfinEmby)
}

func testMediaServerSignInJellyfinEmby(t *testing.T, database store.DatabaseConfig) {
	h := openIdentityApp(t, func(c *Config) { c.Database = database })
	h.rotatePeers = true
	ctx := t.Context()
	owner := h.login()
	servers := map[string]*mediaservertest.Jellyfin{}
	ids := map[string]string{}
	for _, kind := range []string{"jellyfin", "emby"} {
		server := mediaservertest.NewJellyfin(kind + "-server-id")
		t.Cleanup(server.Server.Close)
		server.SetUser(mediaservertest.JellyfinUser{ID: kind + "-dana", Name: "Dana", Password: "pw-dana"})
		servers[kind] = server
		ids[kind] = h.createMediaServer(owner, map[string]any{"kind": kind, "name": kind, "url": server.URL(), "signInPolicy": "anyone_with_access"})
	}
	h.expect(h.send("POST", "/api/v1/media-servers", mediaServerJSON(t, map[string]any{"kind": "jellyfin", "name": "x",
		"url": servers["jellyfin"].URL(), "machineIdentifier": "m"}), cookieCredential(owner)), 422, "validation_failed")

	for _, kind := range []string{"jellyfin", "emby"} {
		id := ids[kind]
		// Exactly one of a token and a username.
		h.expect(h.send("POST", "/api/v1/auth/media-server/"+id, `{}`, credential{}), 422, "validation_failed")
		h.expect(h.send("POST", "/api/v1/auth/media-server/"+id, plexSignInBody("x"), credential{}), 422, "validation_failed")
		h.expect(h.send("POST", "/api/v1/auth/media-server/"+id, passwordSignInBody("Dana", "wrong"), credential{}), 401, "invalid_credentials")
		h.mediaSignIn(id, passwordSignInBody("Dana", "pw-dana"))
		ident := h.mediaIdentity(kind+":"+kind+"-server-id", kind+"-dana")
		if ident.MediaServerID != id {
			t.Fatalf("%s identity %+v", kind, ident)
		}
		if servers[kind].LiveTokens() != 0 {
			t.Fatalf("%s: the server's access token was not ended", kind)
		}
	}
	// Both servers' users are separate identities; the second Dana got a
	// suffix rather than being linked to the first (IAM-011).
	dana, dana2 := h.userNamed("Dana"), h.userNamed("Dana-2")
	if dana.ID == dana2.ID || h.assignmentsOf(dana2)[0].Source != roleassignment.SourceMediaServerDefault {
		t.Fatal("the Emby user was linked to the Jellyfin user")
	}

	// Service users never sign in with a media-server identity (IAM-010),
	// even with an identity row planted for them.
	service, err := h.core.store.Catalog.User.Create().SetID(uuid.NewString()).SetKind(user.KindService).SetUsername("svc").
		SetUsernameFolded("svc").SetRole(user.RoleService).Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	servers["jellyfin"].SetUser(mediaservertest.JellyfinUser{ID: "jf-svc", Name: "svc", Password: "pw-svc"})
	if err := h.core.store.Catalog.Identity.Create().SetID(uuid.NewString()).SetUserID(service.ID).SetProvider("jellyfin:jellyfin-server-id").
		SetSubject("jf-svc").SetMediaServerID(ids["jellyfin"]).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	h.expect(h.send("POST", "/api/v1/auth/media-server/"+ids["jellyfin"], passwordSignInBody("svc", "pw-svc"), credential{}), 403, "account_disabled")
	if n, _ := h.core.store.Catalog.Session.Query().Where(session.UserIDEQ(service.ID)).Count(ctx); n != 0 {
		t.Fatal("a service user got a session")
	}

	// existing_users refuses an unknown account but admits a known one.
	h.expect(h.send("PUT", "/api/v1/media-servers/"+ids["emby"], mediaServerJSON(t, map[string]any{"kind": "emby", "name": "emby",
		"url": servers["emby"].URL(), "signInPolicy": "existing_users"}), cookieCredential(owner)), 200, "")
	servers["emby"].SetUser(mediaservertest.JellyfinUser{ID: "emby-erin", Name: "erin", Password: "pw-erin"})
	h.expect(h.send("POST", "/api/v1/auth/media-server/"+ids["emby"], passwordSignInBody("erin", "pw-erin"), credential{}), 403, "not_provisioned")
	h.mediaSignIn(ids["emby"], passwordSignInBody("Dana", "pw-dana"))

	// Linking (IAM-011): a signed-in user proves the account in the same
	// request; an identity of someone else is refused.
	carol := h.addUser("carol", user.RoleMember)
	carolSession := h.loginAs(carol.Username)
	link := "/api/v1/auth/media-server/" + ids["emby"] + "/link"
	h.expect(h.send("POST", link, passwordSignInBody("erin", "wrong"), cookieCredential(carolSession)), 422, "validation_failed")
	h.expect(h.send("POST", link, passwordSignInBody("Dana", "pw-dana"), cookieCredential(carolSession)), 409, "conflict")
	version := h.userNamed("carol").PrincipalVersion
	h.expect(h.send("POST", link, passwordSignInBody("erin", "pw-erin"), cookieCredential(carolSession)), 204, "")
	if ident := h.mediaIdentity("emby:emby-server-id", "emby-erin"); ident.UserID != carol.ID {
		t.Fatalf("linked identity %+v", ident)
	}
	if h.userNamed("carol").PrincipalVersion <= version {
		t.Fatal("linking did not bump principal_version")
	}
	h.expect(h.send("GET", "/api/v1/auth/me", "", cookieCredential(carolSession)), 200, "")
	h.expect(h.send("POST", link, passwordSignInBody("erin", "pw-erin"), cookieCredential(carolSession)), 204, "")
	h.mediaSignIn(ids["emby"], passwordSignInBody("erin", "pw-erin"))
	if rows := h.assignmentsOf(h.userNamed("carol")); len(rows) != 1 || rows[0].Source != roleassignment.SourceManual {
		t.Fatalf("carol assignments %+v", rows)
	}
	// Linking needs a session: an unauthenticated request is refused.
	h.expect(h.send("POST", link, passwordSignInBody("erin", "pw-erin"), credential{}), 401, "unauthenticated")

	// IAM-058: failures count against the IP; the 31st attempt is throttled
	// even with the right password, and every failure is audited.
	before := len(h.audit("auth.login"))
	for range 30 {
		h.expect(h.sendFrom("10.20.30.40", "POST", "/api/v1/auth/media-server/"+ids["jellyfin"],
			passwordSignInBody(uuid.NewString(), "guess"), credential{}), 401, "invalid_credentials")
	}
	h.expect(h.sendFrom("10.20.30.40", "POST", "/api/v1/auth/media-server/"+ids["jellyfin"],
		passwordSignInBody("Dana", "pw-dana"), credential{}), 429, "login_throttled")
	if got := len(h.audit("auth.login")) - before; got != 30 {
		t.Fatalf("%d sign-in audits, want 30", got)
	}
	// Five failures against one username delay that username alone.
	for range 5 {
		h.expect(h.send("POST", "/api/v1/auth/media-server/"+ids["jellyfin"], passwordSignInBody("Dana", "nope"), credential{}), 401, "invalid_credentials")
	}
	h.expect(h.send("POST", "/api/v1/auth/media-server/"+ids["jellyfin"], passwordSignInBody("Dana", "pw-dana"), credential{}), 429, "login_throttled")
	// A local password sign-in of a user with the same name is not delayed.
	h.expect(h.send("POST", "/api/v1/auth/login", loginBody("carol", identityPassword), credential{}), 204, "")
}
