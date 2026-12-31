package app

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/google/uuid"
	"golang.org/x/crypto/argon2"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/apikey"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

const identityPassword = "fixture testing password"
const identityOrigin = "http://127.0.0.1:7979"

type identityHarness struct {
	t       *testing.T
	core    *App
	handler http.Handler
	mu      sync.Mutex
	clock   time.Time
	// rotatePeers spreads requests over loopback peers so long flows stay
	// under the process-local sign-in admission limit.
	rotatePeers bool
	requests    int
	config      Config
}

func openIdentityApp(t *testing.T, mutate func(*Config)) *identityHarness {
	t.Helper()
	config := identityConfig(t)
	if mutate != nil {
		mutate(&config)
	}
	h := &identityHarness{t: t, clock: time.Unix(1_900_000_000, 0), config: config}
	h.open()
	t.Cleanup(func() { _ = h.core.Close() })
	return h
}

func identityConfig(t *testing.T) Config {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"downloads", "library"} {
		if err := os.Mkdir(filepath.Join(base, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(base, "owner"), []byte(identityPassword), 0600); err != nil {
		t.Fatal(err)
	}
	return Config{
		StateDir: filepath.Join(base, "state"), DownloadDir: filepath.Join(base, "downloads"),
		LibraryDir: filepath.Join(base, "library"), IndexerOrigin: "http://127.0.0.1:1", IndexerKey: "fixture-key",
		NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader-key",
		OwnerName: "fixture-owner", OwnerPasswordFile: filepath.Join(base, "owner"),
	}
}

// open starts the app on the harness's state directory with the harness
// clock; reopen closes it first, as a process restart does.
func (h *identityHarness) open() {
	h.t.Helper()
	core, err := Open(h.t.Context(), h.config)
	if err != nil {
		h.t.Fatal(err)
	}
	core.credentials.SetClockForTest(func() time.Time {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.clock
	})
	h.core = core
	if h.handler, err = httpapi.New(core, identityOrigin); err != nil {
		h.t.Fatal(err)
	}
}

func (h *identityHarness) reopen() {
	h.t.Helper()
	if err := h.core.Close(); err != nil {
		h.t.Fatal(err)
	}
	h.open()
}

func (h *identityHarness) advance(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clock = h.clock.Add(d)
}

type credential struct {
	cookie *http.Cookie
	header [2]string
}

func cookieCredential(c *http.Cookie) credential { return credential{cookie: c} }
func keyCredential(name, value string) credential {
	return credential{header: [2]string{name, value}}
}

func (h *identityHarness) send(method, route, body string, cred credential) *httptest.ResponseRecorder {
	h.t.Helper()
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, h.request(method, route, body, cred))
	return w
}

func (h *identityHarness) request(method, route, body string, cred credential) *http.Request {
	h.t.Helper()
	r := httptest.NewRequest(method, route, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:50000"
	if h.rotatePeers {
		h.requests++
		r.RemoteAddr = fmt.Sprintf("127.0.%d.%d:50000", h.requests/250, h.requests%250+1)
	}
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
	return r
}

func (h *identityHarness) expect(w *httptest.ResponseRecorder, status int, code string) {
	h.t.Helper()
	if w.Code != status || (code != "" && !strings.Contains(w.Body.String(), `"code":"`+code+`"`)) {
		h.t.Fatalf("got %d %s, want %d %s", w.Code, w.Body, status, code)
	}
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(w.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode %s: %v", w.Body, err)
	}
	return value
}

func loginBody(name, password string) string {
	body, _ := json.Marshal(map[string]string{"username": name, "password": password})
	return string(body)
}

// login signs in with the password and returns the cookie (204 or enrol-totp).
func (h *identityHarness) login() *http.Cookie {
	h.t.Helper()
	w := h.send("POST", "/api/v1/auth/login", loginBody("fixture-owner", identityPassword), credential{})
	if (w.Code != 204 && w.Code != 200) || len(w.Result().Cookies()) != 2 {
		h.t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	return w.Result().Cookies()[0]
}

// enrol completes TOTP enrolment for the session and returns the secret and
// recovery codes.
func (h *identityHarness) enrol(c *http.Cookie) ([]byte, []string) {
	h.t.Helper()
	w := h.send("POST", "/api/v1/auth/totp/enrolment", "", cookieCredential(c))
	h.expect(w, 201, "")
	enrolment := decode[struct{ Secret, OtpauthUri string }](h.t, w)
	secret, err := base32NoPad.DecodeString(enrolment.Secret)
	if err != nil || !strings.HasPrefix(enrolment.OtpauthUri, "otpauth://totp/Bonnyread:fixture-owner?") {
		h.t.Fatalf("enrolment %+v: %v", enrolment, err)
	}
	h.expect(h.send("POST", "/api/v1/auth/totp/enrolment/confirm", `{"code":"000000"}`, cookieCredential(c)), 422, "validation_failed")
	w = h.send("POST", "/api/v1/auth/totp/enrolment/confirm", `{"code":"`+h.code(secret, 0)+`"}`, cookieCredential(c))
	h.expect(w, 200, "")
	codes := decode[struct{ RecoveryCodes []string }](h.t, w).RecoveryCodes
	if len(codes) != recoveryCodeCount {
		h.t.Fatalf("got %d recovery codes", len(codes))
	}
	return secret, codes
}

func (h *identityHarness) code(secret []byte, offset int64) string {
	return fixtureTOTPCode(secret, h.core.clock().Add(time.Duration(offset)*totpPeriod*time.Second))
}

func (h *identityHarness) audit(action string) []*ent.AuditEvent {
	h.t.Helper()
	rows, err := h.core.store.Catalog.AuditEvent.Query().Where(auditevent.ActionEQ(action)).Order(ent.Asc(auditevent.FieldAt)).All(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

func (h *identityHarness) addUser(name string, role user.Role) *ent.User {
	h.t.Helper()
	phc, err := identity.NewPasswordHash(identityPassword)
	if err != nil {
		h.t.Fatal(err)
	}
	u, err := h.core.store.Catalog.User.Create().SetID(uuid.Must(uuid.NewV7()).String()).SetKind(user.KindHuman).
		SetUsername(name).SetUsernameFolded(identity.FoldUsername(name)).SetRole(role).SetPasswordHash(phc).Save(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.core.store.Catalog.RoleAssignment.Create().SetUserID(u.ID).SetRole(roleassignment.Role(role)).
		SetSource(roleassignment.SourceManual).Exec(h.t.Context()); err != nil {
		h.t.Fatal(err)
	}
	return u
}

func (h *identityHarness) loginAs(name string) *http.Cookie {
	h.t.Helper()
	w := h.send("POST", "/api/v1/auth/login", loginBody(name, identityPassword), credential{})
	if len(w.Result().Cookies()) != 2 {
		h.t.Fatalf("login %s: %d %s", name, w.Code, w.Body)
	}
	return w.Result().Cookies()[0]
}

func TestTOTPEnrolmentSecondStepReplayAndRecoveryCodes(t *testing.T) {
	h := openIdentityApp(t, nil)
	h.rotatePeers = true
	session := h.login()
	other := h.login()
	me := decode[struct {
		LoopbackOnly bool
		Totp         struct{ Enrolled, Required, EnrolmentRequired bool }
	}](t, h.send("GET", "/api/v1/auth/me", "", cookieCredential(session)))
	if !me.LoopbackOnly || me.Totp.Enrolled || me.Totp.Required || me.Totp.EnrolmentRequired {
		t.Fatalf("before enrolment: %+v", me)
	}

	secret, codes := h.enrol(session)
	h.expect(h.send("POST", "/api/v1/auth/totp/enrolment", "", cookieCredential(session)), 409, "conflict")
	// The bump keeps the enrolling session and signs out the other one.
	h.expect(h.send("GET", "/api/v1/items", "", cookieCredential(session)), 200, "")
	h.expect(h.send("GET", "/api/v1/items", "", cookieCredential(other)), 401, "credential_revoked")
	if rows := h.audit("auth.totp.enrolled"); len(rows) != 1 || rows[0].ActorCredentialKind != auditevent.ActorCredentialKindSession {
		t.Fatalf("enrolment audit rows: %+v", rows)
	}

	// Password sign-in now asks for a second step and sets no cookie.
	step := func() string {
		w := h.send("POST", "/api/v1/auth/login", loginBody("fixture-owner", identityPassword), credential{})
		h.expect(w, 200, "")
		if len(w.Result().Cookies()) != 0 {
			t.Fatal("TOTP step set a cookie")
		}
		body := decode[struct{ Step, Challenge string }](t, w)
		if body.Step != "totp" || body.Challenge == "" {
			t.Fatalf("login step %+v", body)
		}
		return body.Challenge
	}
	complete := func(challenge, field, value string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"challenge": challenge, field: value})
		return h.send("POST", "/api/v1/auth/login/totp", string(body), credential{})
	}
	challenge := step()
	// The challenge alone is not a credential.
	h.expect(h.send("GET", "/api/v1/items", "", cookieCredential(&http.Cookie{Name: "__Host-br_session", Value: challenge})), 401, "unauthenticated")
	// The code used for enrolment cannot be used again (replay), nor can a code two steps away.
	h.expect(complete(challenge, "code", h.code(secret, 0)), 401, "invalid_credentials")
	h.expect(complete(challenge, "code", h.code(secret, 2)), 401, "invalid_credentials")
	next := h.code(secret, 1)
	w := complete(challenge, "code", next)
	h.expect(w, 204, "")
	if len(w.Result().Cookies()) != 2 {
		t.Fatal("TOTP sign-in set no cookie")
	}
	// The challenge is single-use and the accepted code is not accepted twice.
	h.expect(complete(challenge, "code", h.code(secret, 1)), 401, "invalid_credentials")
	h.expect(complete(step(), "code", next), 401, "invalid_credentials")

	// A later step's code works once time moves on.
	h.advance(totpPeriod * time.Second)
	h.expect(complete(step(), "code", h.code(secret, 1)), 204, "")

	// Recovery codes are single-use and accepted with any case and separators.
	h.expect(complete(step(), "recoveryCode", strings.ToUpper(codes[0])), 204, "")
	h.expect(complete(step(), "recoveryCode", codes[0]), 401, "invalid_credentials")
	if rows := h.audit("auth.recovery_code.used"); len(rows) != 1 || rows[0].ActorUserID == "" {
		t.Fatalf("recovery code audit rows: %+v", rows)
	}
	remaining := decode[struct {
		Totp struct{ RecoveryCodesRemaining int }
	}](t, h.send("GET", "/api/v1/auth/me", "", cookieCredential(session)))
	if remaining.Totp.RecoveryCodesRemaining != recoveryCodeCount-1 {
		t.Fatalf("remaining recovery codes %d", remaining.Totp.RecoveryCodesRemaining)
	}
	// Five failures end the challenge, even for a correct code afterwards.
	// Each wrong code also counts for login throttling (IAM-058), whose delay
	// after the user's fifth failure is waited out between attempts.
	challenge = step()
	for range challengeAttempts {
		h.expect(complete(challenge, "code", "000000"), 401, "invalid_credentials")
		h.advance(20 * time.Second)
	}
	h.advance(totpPeriod * time.Second)
	h.expect(complete(challenge, "code", h.code(secret, 1)), 401, "invalid_credentials")
	// An expired challenge is refused.
	challenge = step()
	h.advance(challengeLifetime + time.Second)
	h.expect(complete(challenge, "code", h.code(secret, 0)), 401, "invalid_credentials")
	denied := 0
	for _, row := range h.audit("auth.login") {
		if row.Outcome == auditevent.OutcomeDenied && row.Diff["method"] == "password+totp" {
			denied++
		}
	}
	if denied < challengeAttempts {
		t.Fatalf("%d denied TOTP sign-ins audited", denied)
	}

	// Recovery codes can be replaced; old ones stop working.
	h.advance(totpPeriod * time.Second)
	w = h.send("POST", "/api/v1/auth/totp/recovery-codes", `{"code":"`+h.code(secret, 0)+`"}`, cookieCredential(session))
	h.expect(w, 200, "")
	fresh := decode[struct{ RecoveryCodes []string }](t, w).RecoveryCodes
	h.expect(complete(step(), "recoveryCode", codes[1]), 401, "invalid_credentials")

	// Loopback-only: TOTP is optional, so it can be disabled with a recovery code.
	// The failures above throttle the user (IAM-058) until the window ends.
	h.advance(throttleWindow)
	h.expect(h.send("POST", "/api/v1/auth/totp/disable", `{"code":"000000"}`, cookieCredential(session)), 422, "validation_failed")
	h.expect(h.send("POST", "/api/v1/auth/totp/disable", `{"recoveryCode":"`+fresh[0]+`"}`, cookieCredential(session)), 204, "")
	h.expect(h.send("POST", "/api/v1/auth/login", loginBody("fixture-owner", identityPassword), credential{}), 204, "")
	if len(h.audit("auth.totp.disabled")) != 1 {
		t.Fatal("TOTP disable was not audited")
	}
}

func TestTOTPMandatoryForOwnerWhenNotLoopbackOnly(t *testing.T) {
	h := openIdentityApp(t, func(c *Config) { c.ListenAddress, c.PublicOrigin = "0.0.0.0:7979", identityOrigin })
	w := h.send("POST", "/api/v1/auth/login", loginBody("fixture-owner", identityPassword), credential{})
	h.expect(w, 200, "")
	if step := decode[struct{ Step string }](t, w).Step; step != "enrol-totp" || len(w.Result().Cookies()) != 2 {
		t.Fatalf("login step %q with %d cookies", step, len(w.Result().Cookies()))
	}
	session := w.Result().Cookies()[0]
	// Protected routes without an enrolment exemption are blocked.
	for _, route := range []string{
		"/api/v1/items", "/api/v1/audit-events", "/api/v1/api-keys", "/api/v1/events",
		"/api/v1/openapi.json", "/metrics", "/metrics/cluster",
	} {
		h.expect(h.send("GET", route, "", cookieCredential(session)), 403, "totp_enrolment_required")
	}
	h.expect(h.send("GET", "/api/v1/meta", "", credential{}), 200, "")
	me := decode[struct {
		LoopbackOnly bool
		Totp         struct{ Required, EnrolmentRequired bool }
	}](t, h.send("GET", "/api/v1/auth/me", "", cookieCredential(session)))
	if me.LoopbackOnly || !me.Totp.Required || !me.Totp.EnrolmentRequired {
		t.Fatalf("state not visible: %+v", me)
	}
	secret, _ := h.enrol(session)
	h.expect(h.send("GET", "/api/v1/items", "", cookieCredential(session)), 200, "")
	h.expect(h.send("GET", "/api/v1/openapi.json", "", cookieCredential(session)), 200, "")
	// Mandatory TOTP cannot be disabled.
	h.expect(h.send("POST", "/api/v1/auth/totp/disable", `{"code":"`+h.code(secret, 1)+`"}`, cookieCredential(session)), 409, "totp_required")

	// A Manager is not required to use TOTP.
	h.addUser("manager", user.RoleManager)
	h.expect(h.send("POST", "/api/v1/auth/login", loginBody("manager", identityPassword), credential{}), 204, "")
}

func TestAPIKeysAreHashedShownOnceScopedAndRevocable(t *testing.T) {
	h := openIdentityApp(t, nil)
	session := h.login()
	w := h.send("POST", "/api/v1/api-keys", `{"name":"reader","permissions":["library:read"]}`, cookieCredential(session))
	h.expect(w, 201, "")
	created := decode[struct {
		Secret string
		ApiKey struct {
			ID, Hint  string
			ExpiresAt *time.Time
			Owner     struct{ Kind string }
		}
	}](t, w)
	if !regexp.MustCompile(`^brk_[a-z2-7]{16}_[A-Za-z0-9_-]{43}$`).MatchString(created.Secret) {
		t.Fatalf("secret format %q", created.Secret)
	}
	id, raw, _ := identity.ParseBearer(created.Secret, identity.ApiKeyPrefix)
	if id != created.ApiKey.ID || created.ApiKey.Hint != raw[:4] || created.ApiKey.Owner.Kind != "human" ||
		created.ApiKey.ExpiresAt == nil || created.ApiKey.ExpiresAt.Sub(time.Now()) < 364*24*time.Hour {
		t.Fatalf("created key %+v", created.ApiKey)
	}
	// Only the SHA-256 of the secret is stored, and no later response repeats it.
	row, err := h.core.store.Catalog.APIKey.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(raw))
	if !bytes.Equal(row.SecretHash, sum[:]) || strings.Contains(string(row.SecretHash), raw) {
		t.Fatal("stored key is not the SHA-256 of the secret")
	}
	list := h.send("GET", "/api/v1/api-keys", "", cookieCredential(session))
	h.expect(list, 200, "")
	audit := h.send("GET", "/api/v1/audit-events", "", cookieCredential(session))
	for _, body := range []string{list.Body.String(), audit.Body.String()} {
		if strings.Contains(body, raw) || !strings.Contains(list.Body.String(), id) {
			t.Fatal("a later response contains the secret, or the list lacks the key")
		}
	}

	// Accepted in either header, never in the query string.
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("X-Api-Key", created.Secret)), 200, "")
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("Authorization", "Bearer "+created.Secret)), 200, "")
	h.expect(h.send("GET", "/api/v1/items?apikey="+url.QueryEscape(created.Secret), "", credential{}), 400, "query_credential_rejected")
	h.expect(h.send("GET", "/api/v1/items?x="+url.QueryEscape(created.Secret), "", credential{}), 400, "query_credential_rejected")
	// Both headers at once are ambiguous; a wrong secret is unknown.
	both := httptest.NewRequest("GET", "/api/v1/items", nil)
	both.Header.Set("X-Api-Key", created.Secret)
	both.Header.Set("Authorization", "Bearer "+created.Secret)
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, both)
	h.expect(rec, 400, "ambiguous_credentials")
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("X-Api-Key", created.Secret[:len(created.Secret)-1]+"x")), 401, "unauthenticated")
	// The key's permission list narrows the Owner's rights (one authoriser).
	h.expect(h.send("GET", "/api/v1/audit-events", "", keyCredential("X-Api-Key", created.Secret)), 403, "forbidden")
	if rows := h.audit("audit:read"); len(rows) != 1 || rows[0].Outcome != auditevent.OutcomeDenied || rows[0].ActorCredentialKind != auditevent.ActorCredentialKindAPIKey {
		t.Fatalf("denied request audit rows: %+v", rows)
	}
	// Bearer requests skip the same-origin check but session-only operations refuse keys.
	h.expect(h.send("POST", "/api/v1/api-keys", `{"name":"again","preset":"metrics"}`, keyCredential("X-Api-Key", created.Secret)), 403, "forbidden")

	// Revoked keys are refused with credential_revoked.
	h.expect(h.send("DELETE", "/api/v1/api-keys/"+id, "", cookieCredential(session)), 204, "")
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("X-Api-Key", created.Secret)), 401, "credential_revoked")
	h.expect(h.send("DELETE", "/api/v1/api-keys/"+id, "", cookieCredential(session)), 204, "")
	if len(h.audit("credential.created")) != 1 || len(h.audit("credential.revoked")) != 1 {
		t.Fatal("key create and revoke were not each audited once")
	}

	// Expired keys are refused with credential_expired.
	w = h.send("POST", "/api/v1/api-keys", `{"name":"short","permissions":["library:read"],"expiresAt":"`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}`, cookieCredential(session))
	h.expect(w, 201, "")
	short := decode[struct{ Secret string }](t, w).Secret
	shortID, _, _ := identity.ParseBearer(short, identity.ApiKeyPrefix)
	expirySQL := store.Bind(h.core.store.IsPostgres(), "UPDATE api_keys SET expires_at = ? WHERE id = ?")
	if _, err := h.core.store.State.DB.ExecContext(t.Context(), expirySQL, time.Now().Add(-time.Minute).UTC(), shortID); err != nil {
		t.Fatal(err)
	}
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("X-Api-Key", short)), 401, "credential_expired")

	// Validation: unknown permissions, human keys without expiry, preset and list together.
	for _, body := range []string{
		`{"name":"bad","permissions":["library:fly"]}`,
		`{"name":"bad","permissions":["library:read"],"neverExpires":true}`,
		`{"name":"bad","preset":"metrics","permissions":["metrics:read"]}`,
		`{"name":"bad"}`,
	} {
		h.expect(h.send("POST", "/api/v1/api-keys", body, cookieCredential(session)), 422, "validation_failed")
	}

	// Metrics scraper preset: a service account with metrics:read and no expiry.
	w = h.send("POST", "/api/v1/api-keys", `{"name":"prometheus","preset":"metrics","serviceAccount":true,"neverExpires":true}`, cookieCredential(session))
	h.expect(w, 201, "")
	type serviceKey struct {
		Secret string
		ApiKey struct {
			Permissions []string
			ExpiresAt   *time.Time
			Owner       struct{ Id, Kind, Role, Username string }
		}
	}
	metrics := decode[serviceKey](t, w)
	if metrics.ApiKey.Owner.Kind != "service" || metrics.ApiKey.Owner.Role != "service" || metrics.ApiKey.ExpiresAt != nil ||
		strings.Join(metrics.ApiKey.Permissions, ",") != "metrics:read" {
		t.Fatalf("metrics preset key %+v", metrics.ApiKey)
	}
	type keyPrincipal struct {
		CredentialKind string
		Permissions    []string
		Assignments    []struct{ Role string }
		User           struct{ Kind string }
	}
	whoami := func(secret string) keyPrincipal {
		t.Helper()
		w := h.send("GET", "/api/v1/auth/me", "", keyCredential("Authorization", "Bearer "+secret))
		h.expect(w, 200, "")
		return decode[keyPrincipal](t, w)
	}
	// A new service account has no assignment, so no scope (IAM-071): its
	// key authenticates but is authorised for nothing until one is added.
	me := whoami(metrics.Secret)
	if me.CredentialKind != "api_key" || me.User.Kind != "service" || len(me.Permissions) != 0 || len(me.Assignments) != 0 {
		t.Fatalf("unassigned metrics principal %+v", me)
	}
	h.expect(h.send("GET", "/metrics", "", keyCredential("X-Api-Key", metrics.Secret)), 403, "forbidden")
	userRows := h.audit("user.created")
	if after, _ := userRows[len(userRows)-1].Diff["after"].(map[string]any); after["kind"] != "service" || len(after["assignments"].([]any)) != 0 {
		t.Fatalf("service user.created diff %v", userRows[len(userRows)-1].Diff)
	}
	if rows := h.audit("role.assigned"); len(rows) != 0 {
		t.Fatalf("service account creation recorded role.assigned: %+v", rows)
	}
	h.expect(h.send("POST", "/api/v1/users/"+metrics.ApiKey.Owner.Id+"/role-assignments", `{"role":"service"}`, cookieCredential(session)), 201, "")
	me = whoami(metrics.Secret)
	if strings.Join(me.Permissions, ",") != "metrics:read" || len(me.Assignments) != 1 || me.Assignments[0].Role != "service" {
		t.Fatalf("assigned metrics principal %+v", me)
	}
	h.expect(h.send("GET", "/metrics", "", keyCredential("X-Api-Key", metrics.Secret)), 200, "")
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("X-Api-Key", metrics.Secret)), 403, "forbidden")
	// Service accounts cannot sign in interactively.
	h.expect(h.send("POST", "/api/v1/auth/login", loginBody("prometheus", ""+identityPassword), credential{}), 401, "invalid_credentials")
	// Automation preset.
	w = h.send("POST", "/api/v1/api-keys", `{"name":"automation","preset":"automation","serviceAccount":true}`, cookieCredential(session))
	h.expect(w, 201, "")
	auto := decode[serviceKey](t, w)
	automation := auto.Secret
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("X-Api-Key", automation)), 403, "forbidden")
	h.expect(h.send("POST", "/api/v1/users/"+auto.ApiKey.Owner.Id+"/role-assignments", `{"role":"service"}`, cookieCredential(session)), 201, "")
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("X-Api-Key", automation)), 200, "")
	h.expect(h.send("GET", "/api/v1/naming/schemes", "", keyCredential("X-Api-Key", automation)), 403, "forbidden")
}

func TestAPIKeyPermissionsAreASubsetOfTheCreator(t *testing.T) {
	h := openIdentityApp(t, nil)
	h.addUser("manager", user.RoleManager)
	manager := h.loginAs("manager")
	h.expect(h.send("POST", "/api/v1/api-keys", `{"name":"reader","permissions":["library:read"]}`, cookieCredential(manager)), 201, "")
	h.expect(h.send("POST", "/api/v1/api-keys", `{"name":"auditor","permissions":["audit:read"]}`, cookieCredential(manager)), 422, "validation_failed")
	// A Manager may not create service accounts (user:create).
	h.expect(h.send("POST", "/api/v1/api-keys", `{"name":"svc","permissions":["library:read"],"serviceAccount":true}`, cookieCredential(manager)), 403, "forbidden")
	// A Manager sees only its own keys and cannot revoke the Owner's.
	owner := h.login()
	w := h.send("POST", "/api/v1/api-keys", `{"name":"owner key","permissions":["library:read"]}`, cookieCredential(owner))
	h.expect(w, 201, "")
	ownerKey := decode[struct{ ApiKey struct{ ID string } }](t, w).ApiKey.ID
	list := decode[struct{ Items []struct{ Name string } }](t, h.send("GET", "/api/v1/api-keys", "", cookieCredential(manager)))
	if len(list.Items) != 1 || list.Items[0].Name != "reader" {
		t.Fatalf("manager list %+v", list)
	}
	h.expect(h.send("DELETE", "/api/v1/api-keys/"+ownerKey, "", cookieCredential(manager)), 404, "not_found")
	all := decode[struct{ Items []struct{ Name string } }](t, h.send("GET", "/api/v1/api-keys", "", cookieCredential(owner)))
	if len(all.Items) != 2 {
		t.Fatalf("owner list %+v", all)
	}
}

// TestRoleChangeKeepsCredentialsWithNewRights: a role change bumps
// principal_version but, per F2 step 5, the user's sessions and keys keep
// working with the new rights from their next request.
func TestRoleChangeKeepsCredentialsWithNewRights(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := h.login()
	admin := h.addUser("admin", user.RoleAdmin)
	adminSession := h.loginAs("admin")
	w := h.send("POST", "/api/v1/api-keys", `{"name":"admin key","permissions":["library:read"]}`, cookieCredential(adminSession))
	h.expect(w, 201, "")
	adminKey := decode[struct{ Secret string }](t, w).Secret
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("X-Api-Key", adminKey)), 200, "")

	// An Admin may not change Owner or Admin roles (IAM-073); the attempt is audited.
	ownerID := decode[struct{ User struct{ ID string } }](t, h.send("GET", "/api/v1/auth/me", "", cookieCredential(owner))).User.ID
	h.expect(h.send("PUT", "/api/v1/users/"+ownerID+"/role", `{"role":"manager"}`, cookieCredential(adminSession)), 403, "forbidden")
	if rows := h.audit("user:update"); len(rows) != 1 || rows[0].Outcome != auditevent.OutcomeDenied {
		t.Fatalf("denied role change audit rows %+v", rows)
	}
	// The last Owner cannot be demoted.
	h.expect(h.send("PUT", "/api/v1/users/"+ownerID+"/role", `{"role":"admin"}`, cookieCredential(owner)), 409, "last_owner")
	h.expect(h.send("PUT", "/api/v1/users/"+admin.ID+"/role", `{"role":"service"}`, cookieCredential(owner)), 422, "validation_failed")

	// Demoting the Admin bumps its principal_version in the same transaction
	// as the change and its audit row.
	w = h.send("PUT", "/api/v1/users/"+admin.ID+"/role", `{"role":"viewer"}`, cookieCredential(owner))
	h.expect(w, 200, "")
	updated, err := h.core.store.Catalog.User.Get(t.Context(), admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Role != user.RoleViewer || updated.PrincipalVersion != admin.PrincipalVersion+1 {
		t.Fatalf("role %s version %d", updated.Role, updated.PrincipalVersion)
	}
	rows := h.audit("role.assigned")
	if len(rows) != 1 || rows[0].TargetID != admin.ID || rows[0].Diff["before"].(map[string]any)["role"] != "admin" {
		t.Fatalf("role audit rows %+v", rows)
	}
	// The existing session and key keep working, with the Viewer's rights.
	h.expect(h.send("GET", "/api/v1/audit-events", "", cookieCredential(adminSession)), 403, "forbidden")
	h.expect(h.send("GET", "/api/v1/items", "", cookieCredential(adminSession)), 200, "")
	h.expect(h.send("GET", "/api/v1/items", "", keyCredential("X-Api-Key", adminKey)), 200, "")
	// A fresh session gets the same rights.
	viewer := h.loginAs("admin")
	h.expect(h.send("GET", "/api/v1/items", "", cookieCredential(viewer)), 200, "")
	h.expect(h.send("GET", "/api/v1/audit-events", "", cookieCredential(viewer)), 403, "forbidden")
	// The Owner's own session is untouched.
	h.expect(h.send("GET", "/api/v1/items", "", cookieCredential(owner)), 200, "")
}

func TestAuditRowsShareTheTransaction(t *testing.T) {
	h := openIdentityApp(t, nil)
	ctx := t.Context()
	before, err := h.core.store.Catalog.AuditEvent.Query().Count(ctx)
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("injected failure")
	err = h.core.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		if err := log.Record(identity.AuditRecord{Action: "test.rolled_back", Outcome: auditevent.OutcomeOk}); err != nil {
			return err
		}
		if _, err := tx.Catalog.User.Update().AddPrincipalVersion(1).Save(ctx); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("transact returned %v", err)
	}
	after, err := h.core.store.Catalog.AuditEvent.Query().Count(ctx)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := h.core.store.Catalog.User.Query().Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after != before || owner.PrincipalVersion != 1 {
		t.Fatalf("rolled-back work left %d audit rows (was %d) and version %d", after, before, owner.PrincipalVersion)
	}
	// A failed role change (last Owner) leaves no role.assigned row.
	session := h.login()
	h.expect(h.send("PUT", "/api/v1/users/"+owner.ID+"/role", `{"role":"admin"}`, cookieCredential(session)), 409, "last_owner")
	if len(h.audit("role.assigned")) != 0 {
		t.Fatal("failed role change was audited as applied")
	}
}

func TestSignInEventsAndAuditListing(t *testing.T) {
	h := openIdentityApp(t, nil)
	h.expect(h.send("POST", "/api/v1/auth/login", loginBody("fixture-owner", "wrong password value"), credential{}), 401, "invalid_credentials")
	h.expect(h.send("POST", "/api/v1/auth/login", loginBody("nobody-here", identityPassword), credential{}), 401, "invalid_credentials")
	session := h.login()
	h.expect(h.send("POST", "/api/v1/auth/logout", "", cookieCredential(session)), 204, "")
	session = h.login()

	logins := h.audit("auth.login")
	if len(logins) != 4 || logins[0].Outcome != auditevent.OutcomeDenied || logins[0].TargetName != "fixture-owner" ||
		logins[1].TargetName != "" || logins[2].Outcome != auditevent.OutcomeOk || logins[2].Diff["method"] != "password" ||
		logins[0].IP != "127.0.0.1" || logins[0].RequestID == "" {
		t.Fatalf("sign-in audit rows %+v", logins)
	}
	if rows := h.audit("auth.logout"); len(rows) != 1 || rows[0].ActorUserID == "" {
		t.Fatalf("sign-out audit rows %+v", rows)
	}
	if rows := h.audit("user.created"); len(rows) != 1 || rows[0].ActorSystem != "bootstrap" {
		t.Fatalf("bootstrap audit rows %+v", rows)
	}

	// Paging is newest first, cursor-bound to the filters.
	type page struct {
		Items []struct {
			Action, Outcome string
			Actor           struct{ Username string }
		}
		NextCursor *string
	}
	first := decode[page](t, h.send("GET", "/api/v1/audit-events?limit=2", "", cookieCredential(session)))
	if len(first.Items) != 2 || first.NextCursor == nil || first.Items[0].Action != "auth.login" || first.Items[0].Actor.Username != "fixture-owner" {
		t.Fatalf("first page %+v", first)
	}
	second := decode[page](t, h.send("GET", "/api/v1/audit-events?limit=2&cursor="+*first.NextCursor, "", cookieCredential(session)))
	if len(second.Items) != 2 || second.Items[0] == first.Items[1] {
		t.Fatalf("second page %+v", second)
	}
	h.expect(h.send("GET", "/api/v1/audit-events?limit=2&outcome=denied&cursor="+*first.NextCursor, "", cookieCredential(session)), 400, "cursor_mismatch")
	denied := decode[page](t, h.send("GET", "/api/v1/audit-events?outcome=denied&action=auth.login", "", cookieCredential(session)))
	if len(denied.Items) != 2 || denied.NextCursor != nil {
		t.Fatalf("denied filter %+v", denied)
	}
	// No operation updates or deletes audit events (IAM-093).
	h.expect(h.send("DELETE", "/api/v1/audit-events", "", cookieCredential(session)), 405, "")
}

func TestAuditPruneKeepsRetentionWindow(t *testing.T) {
	h := openIdentityApp(t, nil)
	ctx := t.Context()
	now := time.Now().UTC()
	for _, age := range []time.Duration{181 * 24 * time.Hour, 200 * 24 * time.Hour, 179 * 24 * time.Hour} {
		if err := h.core.store.Catalog.AuditEvent.Create().SetID(uuid.Must(uuid.NewV7()).String()).SetAt(now.Add(-age)).
			SetAction("test.aged").SetOutcome(auditevent.OutcomeOk).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := identity.PruneAudit(ctx, h.core.auditTransact, h.core.auditRetentionDays, now)
	if err != nil || deleted != 2 {
		t.Fatalf("pruned %d (%v), want 2", deleted, err)
	}
	if left := h.audit("test.aged"); len(left) != 1 {
		t.Fatalf("%d aged rows left", len(left))
	}
	if rows := h.audit("audit.pruned"); len(rows) != 1 || rows[0].ActorSystem != "job:audit_prune" {
		t.Fatalf("prune audit rows %+v", rows)
	}
	// The worker runs the same prune; nothing is left to delete.
	if err := identity.NewAuditModule(h.core.auditTransact, h.core.auditRetentionDays).Work(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if left := h.audit("test.aged"); len(left) != 1 {
		t.Fatal("worker deleted rows inside the retention window")
	}
	// Retention below seven days is refused at startup; zero means 180.
	if err := (&App{}).setupIdentity(Config{AuditRetentionDays: 3}); err == nil {
		t.Fatal("accepted three days of audit retention")
	}
	defaults := &App{}
	if err := defaults.setupIdentity(Config{}); err != nil || defaults.auditRetentionDays != 180 || !defaults.loopbackOnly {
		t.Fatalf("defaults %+v %v", defaults, err)
	}
}

func TestOwnerBackfillAndRehash(t *testing.T) {
	h := openIdentityApp(t, nil)
	ctx := t.Context()
	// A catalog upgraded from before the users table has only the server row.
	if _, err := h.core.store.Catalog.User.Delete().Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.core.setupOwner(ctx, "", ""); err != nil {
		t.Fatal(err)
	}
	owner, err := h.core.store.Catalog.User.Query().Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if owner.Role != user.RoleOwner || !strings.HasPrefix(owner.PasswordHash, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("backfilled owner %s %q", owner.Role, owner.PasswordHash[:20])
	}
	h.expect(h.send("POST", "/api/v1/auth/login", loginBody("FIXTURE-OWNER", identityPassword), credential{}), 204, "")
	// A weaker stored hash is replaced at the next successful sign-in.
	salt := []byte("0123456789abcdef")
	weak := identity.EncodePHC(salt, argonKey(identityPassword, salt, 19*1024, 2), 19*1024, 2, identity.ArgonThreads)
	if err := h.core.store.Catalog.User.UpdateOne(owner).SetPasswordHash(weak).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	h.expect(h.send("POST", "/api/v1/auth/login", loginBody("fixture-owner", identityPassword), credential{}), 204, "")
	owner, err = h.core.store.Catalog.User.Get(ctx, owner.ID)
	if err != nil || owner.PasswordHash == weak || !strings.Contains(owner.PasswordHash, "m=65536,t=3,p=2") {
		t.Fatalf("hash not upgraded: %v", err)
	}
	if count, err := h.core.store.Catalog.APIKey.Query().Where(apikey.UserIDEQ(owner.ID)).Count(ctx); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func argonKey(password string, salt []byte, memory, iterations uint32) []byte {
	return argon2.IDKey([]byte(password), salt, iterations, memory, identity.ArgonThreads, identity.ArgonKeyLen)
}

// Public challenge and throttle limits exercised by the HTTP integration tests.
const (
	challengeAttempts     = 5
	challengeLifetime     = 5 * time.Minute
	throttleWindow        = 15 * time.Minute
	throttleUserThreshold = 5
	throttleIPThreshold   = 30
)

// TOTP fixtures use the RFC 6238 defaults implemented by a client.
const (
	totpPeriod              = 30
	totpSecretBytes         = 20
	recoveryCodeCount       = 10
	bootstrapSecretLifetime = time.Hour
	setupClaimLifetime      = 10 * time.Minute
	remotePairingLifetime   = 10 * time.Minute
	nativeExchangeLifetime  = 60 * time.Second
)

var base32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

func fixtureTOTPCode(secret []byte, now time.Time) string {
	mac := hmac.New(sha1.New, secret)
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(now.Unix()/totpPeriod))
	mac.Write(counter[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", value%1_000_000)
}

const (
	devicePrefix          = "brd_"
	maxLivePairingSecrets = 10
)
