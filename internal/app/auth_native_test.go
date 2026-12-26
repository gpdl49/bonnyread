package app

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func nativeLoginBody(name, password string) string {
	body, _ := json.Marshal(map[string]any{"username": name, "password": password,
		"client": "native", "device": map[string]string{"name": "Fixture desktop"}})
	return string(body)
}

func (h *identityHarness) expectDevice(credential string) {
	h.t.Helper()
	if !strings.HasPrefix(credential, devicePrefix) {
		h.t.Fatalf("device credential %q", credential)
	}
	h.expect(h.send("GET", "/api/v1/auth/me", "", keyCredential("Authorization", "Bearer "+credential)), 200, "")
}

func TestNativePasswordSignInReturnsDeviceCredential(t *testing.T) {
	h := openIdentityApp(t, nil)
	h.rotatePeers = true
	w := h.send("POST", "/api/v1/auth/login", nativeLoginBody("fixture-owner", identityPassword), credential{})
	h.expect(w, 200, "")
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("native sign-in set a cookie")
	}
	body := decode[struct{ Step, DeviceCredential string }](t, w)
	if body.Step != "device" {
		t.Fatalf("step %+v", body)
	}
	h.expectDevice(body.DeviceCredential)
	// The session the sign-in created was converted, not left behind.
	if n := h.core.store.Catalog.Session.Query().CountX(t.Context()); n != 0 {
		t.Fatalf("%d sessions left after native sign-in", n)
	}
	if rows := h.audit("pairing.claimed"); len(rows) != 1 {
		t.Fatalf("pairing.claimed rows: %d", len(rows))
	}

	// Wrong password, missing device and a device without client are refused.
	h.expect(h.send("POST", "/api/v1/auth/login", nativeLoginBody("fixture-owner", "wrong password here"), credential{}), 401, "invalid_credentials")
	h.expect(h.send("POST", "/api/v1/auth/login", `{"username":"fixture-owner","password":"x","client":"native"}`, credential{}), 422, "validation_failed")
	h.expect(h.send("POST", "/api/v1/auth/login", `{"username":"fixture-owner","password":"x","device":{"name":"d"}}`, credential{}), 422, "validation_failed")
}

func TestNativePasswordSignInWithTOTP(t *testing.T) {
	h := openIdentityApp(t, nil)
	h.rotatePeers = true
	secret, _ := h.enrol(h.login())
	w := h.send("POST", "/api/v1/auth/login", nativeLoginBody("fixture-owner", identityPassword), credential{})
	h.expect(w, 200, "")
	step := decode[struct{ Step, Challenge string }](t, w)
	if step.Step != "totp" {
		t.Fatalf("step %+v", step)
	}
	body, _ := json.Marshal(map[string]any{"challenge": step.Challenge, "code": h.code(secret, 1),
		"client": "native", "device": map[string]string{"name": "Fixture desktop"}})
	w = h.send("POST", "/api/v1/auth/login/totp", string(body), credential{})
	h.expect(w, 200, "")
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("native TOTP step set a cookie")
	}
	h.expectDevice(decode[struct{ DeviceCredential string }](t, w).DeviceCredential)
}

func TestNativeOIDCStartValidation(t *testing.T) {
	h := openIdentityApp(t, nil)
	challenge := strings.Repeat("a", 43)
	for _, query := range []string{
		"client=native&codeChallenge=" + challenge,                                   // no redirect
		"client=native&redirect=bonnyread://auth",                                    // no challenge
		"client=native&redirect=https://evil.example/cb&codeChallenge=" + challenge,  // not loopback or the app scheme
		"client=native&redirect=http://localhost:4000/cb&codeChallenge=" + challenge, // host name, not a loopback IP
		"client=native&redirect=http://127.0.0.1/cb&codeChallenge=" + challenge,      // no port
		"redirect=bonnyread://auth",                                                  // web sign-in with native fields
	} {
		w := h.send("GET", "/api/v1/auth/oidc/fixture/start?"+query, "", credential{})
		if w.Code != 422 {
			t.Errorf("%s: got %d %s", query, w.Code, w.Body)
		}
	}
	// A well-formed native start gets past validation to the provider lookup.
	w := h.send("GET", "/api/v1/auth/oidc/fixture/start?client=native&redirect=http://127.0.0.1:4000/cb&codeChallenge="+challenge, "", credential{})
	if w.Code != 404 {
		t.Fatalf("valid native start: got %d %s", w.Code, w.Body)
	}
}

func TestNativeExchangeIsSingleUseAndBoundToVerifier(t *testing.T) {
	h := openIdentityApp(t, nil)
	h.rotatePeers = true
	verifier := strings.Repeat("v", 64)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	code := func() string {
		t.Helper()
		session := h.login()
		code, err := h.core.NativeExchangeCode(t.Context(), session.Value, challenge)
		if err != nil {
			t.Fatal(err)
		}
		return code
	}
	exchange := func(code, verifier string) *httpResponse {
		body, _ := json.Marshal(map[string]any{"code": code, "codeVerifier": verifier, "device": map[string]string{"name": "Fixture desktop"}})
		w := h.send("POST", "/api/v1/auth/native/exchange", string(body), credential{})
		return &httpResponse{w.Code, w.Body.String(), w.Result().Cookies()}
	}

	first := code()
	got := exchange(first, verifier)
	if got.status != 200 || len(got.cookies) != 0 {
		t.Fatalf("exchange: %d %s", got.status, got.body)
	}
	var claimed struct{ DeviceCredential string }
	if err := json.Unmarshal([]byte(got.body), &claimed); err != nil {
		t.Fatal(err)
	}
	h.expectDevice(claimed.DeviceCredential)
	if got := exchange(first, verifier); got.status != 401 {
		t.Fatalf("replayed code: %d %s", got.status, got.body)
	}

	// A wrong verifier burns nothing but is refused; the right one still works.
	second := code()
	if got := exchange(second, strings.Repeat("w", 64)); got.status != 401 {
		t.Fatalf("wrong verifier: %d %s", got.status, got.body)
	}
	if got := exchange(second, verifier); got.status != 200 {
		t.Fatalf("right verifier after a wrong one: %d %s", got.status, got.body)
	}

	// A tampered or expired code is refused.
	third := code()
	tampered := []byte(third)
	tampered[len(tampered)-2] ^= 1
	if got := exchange(string(tampered), verifier); got.status != 401 {
		t.Fatalf("tampered code: %d %s", got.status, got.body)
	}
	h.advance(nativeExchangeLifetime + time.Second)
	if got := exchange(third, verifier); got.status != 401 {
		t.Fatalf("expired code: %d %s", got.status, got.body)
	}
}

type httpResponse struct {
	status  int
	body    string
	cookies []*http.Cookie
}

func TestNativeOIDCSignInEndToEnd(t *testing.T) {
	h := openIdentityApp(t, nil)
	h.rotatePeers = true
	idp := newFixtureIdP(t, h)
	h.expect(h.send("POST", "/api/v1/auth/oidc-providers", oidcProviderBody("corp", idp.Issuer(),
		map[string]any{"groupRules": []any{map[string]any{"claimValue": "family", "role": "requester"}}}), cookieCredential(h.login())), 201, "")
	verifier := strings.Repeat("n", 64)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	idp.SetUser(alice("family"))
	start := h.send("GET", "/api/v1/auth/oidc/corp/start?client=native&redirect=bonnyread://auth&codeChallenge="+challenge, "", credential{})
	if start.Code != http.StatusFound {
		t.Fatalf("start: %d %s", start.Code, start.Body)
	}
	var state *http.Cookie
	for _, c := range start.Result().Cookies() {
		if c.Name == "bonnyread_oidc" {
			state = c
		}
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(start.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	callback, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	w := h.send("GET", callback.RequestURI(), "", cookieCredential(state))
	if w.Code != http.StatusFound {
		t.Fatalf("callback: %d %s", w.Code, w.Body)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == "bonnyread_session" && c.Value != "" {
			t.Fatal("native callback set a session cookie")
		}
	}
	back, err := url.Parse(w.Header().Get("Location"))
	if err != nil || back.Scheme != "bonnyread" || back.Host != "auth" || back.Query().Get("code") == "" {
		t.Fatalf("native callback redirect %q", w.Header().Get("Location"))
	}
	body, _ := json.Marshal(map[string]any{"code": back.Query().Get("code"), "codeVerifier": verifier,
		"device": map[string]string{"name": "Fixture desktop"}})
	w = h.send("POST", "/api/v1/auth/native/exchange", string(body), credential{})
	h.expect(w, 200, "")
	h.expectDevice(decode[struct{ DeviceCredential string }](t, w).DeviceCredential)

	// A failed native sign-in returns to the app with an error code, not to the web UI.
	w = h.send("GET", "/api/v1/auth/oidc/corp/callback?code=x&state=forged", "", cookieCredential(state))
	if loc := w.Header().Get("Location"); w.Code != http.StatusFound || !strings.HasPrefix(loc, "bonnyread://auth?error=") {
		t.Fatalf("failed native callback: %d %q", w.Code, loc)
	}
}

// A native client sends neither Origin nor Sec-Fetch-Site. It may reach the
// operations that return a credential in the body; the web sign-in, which
// sets a cookie, still needs the same-origin check (IAM-009).
func TestNativeCallerWithoutOriginHeaders(t *testing.T) {
	h := openIdentityApp(t, nil)
	h.rotatePeers = true
	bare := func(route, body string, cookie bool) *httptest.ResponseRecorder {
		t.Helper()
		r := h.request("POST", route, body, credential{})
		r.Header.Del("Origin")
		if cookie {
			r.AddCookie(&http.Cookie{Name: "bonnyread_session", Value: "x"})
		}
		w := httptest.NewRecorder()
		h.handler.ServeHTTP(w, r)
		return w
	}
	w := bare("/api/v1/auth/login", nativeLoginBody("fixture-owner", identityPassword), false)
	h.expect(w, 200, "")
	h.expectDevice(decode[struct{ DeviceCredential string }](t, w).DeviceCredential)

	h.expect(bare("/api/v1/auth/login", loginBody("fixture-owner", identityPassword), false), 403, "csrf_rejected")
	h.expect(bare("/api/v1/auth/login", nativeLoginBody("fixture-owner", identityPassword), true), 403, "csrf_rejected")
	h.expect(bare("/api/v1/auth/login/totp", `{"challenge":"x","code":"000000"}`, false), 403, "csrf_rejected")
	h.expect(bare("/api/v1/auth/native/exchange", `{"code":"x","codeVerifier":"`+strings.Repeat("v", 43)+`","device":{"name":"d"}}`, false), 401, "invalid_credentials")
	h.expect(bare("/api/v1/pairing/claim", `{"code":"ABCD-EFGH-JK","device":{"name":"d"}}`, false), 401, "")
	h.expect(bare("/api/v1/setup/complete", `{"username":"x","password":"fixture testing password"}`, false), 403, "csrf_rejected")
}
