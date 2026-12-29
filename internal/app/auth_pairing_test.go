package app

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

type createdPairing struct {
	Secret, Code, Link string
	Cap                []string
}

func (h *identityHarness) createPairing(session *http.Cookie, body string) createdPairing {
	h.t.Helper()
	w := h.send("POST", "/api/v1/pairing/secrets", body, cookieCredential(session))
	h.expect(w, http.StatusCreated, "")
	return decode[createdPairing](h.t, w)
}

func pairingClaimBody(field, value, device string) string {
	body, _ := json.Marshal(map[string]any{field: value, "device": map[string]string{"name": device}})
	return string(body)
}

func (h *identityHarness) claimDevice(body string) string {
	h.t.Helper()
	w := h.send("POST", "/api/v1/pairing/claim", body, credential{})
	h.expect(w, http.StatusOK, "")
	credential := decode[struct{ DeviceCredential string }](h.t, w).DeviceCredential
	if !strings.HasPrefix(credential, devicePrefix) {
		h.t.Fatalf("device credential %q", credential)
	}
	return credential
}

func bearer(token string) credential { return keyCredential("Authorization", "Bearer "+token) }

// TestRemotePairing covers API-099 and F3: a signed-in user pairs a device by
// code or secret, the cap narrows the device (IAM-054), and secrets are
// single-use, short-lived and bound to their creator.
func TestRemotePairing(t *testing.T) {
	checkPlatformEngines(t, testRemotePairing)
}

func testRemotePairing(t *testing.T, database store.DatabaseConfig) {
	h := openIdentityApp(t, func(c *Config) { c.Database = database })
	ctx := t.Context()
	session := h.login()

	capped := h.createPairing(session, `{"cap":["library:read","library:read"]}`)
	if !regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{2}$`).MatchString(capped.Code) {
		t.Fatalf("entry code %q", capped.Code)
	}
	if len(capped.Secret) != 43 || len(capped.Cap) != 1 || capped.Cap[0] != "library:read" ||
		!strings.HasPrefix(capped.Link, "bonnyread://pair?") || !strings.Contains(capped.Link, "c="+capped.Secret) ||
		!strings.Contains(capped.Link, "s="+h.core.server.InstanceID) {
		t.Fatalf("pairing secret %+v", capped)
	}

	// The code is accepted in lower case, without separators and with look-alikes.
	typed := strings.ToLower(strings.ReplaceAll(capped.Code, "-", ""))
	typed = strings.NewReplacer("0", "o", "1", "l").Replace(typed)
	device := h.claimDevice(pairingClaimBody("code", typed, "Second desktop"))
	h.expect(h.send("GET", "/api/v1/items", "", bearer(device)), http.StatusOK, "")
	h.expect(h.send("GET", "/api/v1/users", "", bearer(device)), http.StatusForbidden, "forbidden")
	// Single use, by code and by secret.
	h.expect(h.send("POST", "/api/v1/pairing/claim", pairingClaimBody("code", capped.Code, "Again"), credential{}), http.StatusUnauthorized, "invalid_credentials")
	h.expect(h.send("POST", "/api/v1/pairing/claim", pairingClaimBody("secret", capped.Secret, "Again"), credential{}), http.StatusUnauthorized, "invalid_credentials")

	full := h.createPairing(session, `{}`)
	uncapped := h.claimDevice(pairingClaimBody("secret", full.Secret, "Laptop"))
	h.expect(h.send("GET", "/api/v1/users", "", bearer(uncapped)), http.StatusOK, "")
	var claims []*ent.AuditEvent
	for _, row := range h.audit("pairing.claimed") {
		if row.Outcome == auditevent.OutcomeOk {
			claims = append(claims, row)
		}
	}
	if len(claims) != 2 || claims[0].Diff["method"] != "remote_pairing" || claims[0].Diff["cap"] == nil || claims[1].Diff["cap"] != nil {
		t.Fatalf("pairing.claimed audit %+v", claims)
	}
	if created := h.audit("pairing.created"); len(created) != 2 {
		t.Fatalf("pairing.created audit %d", len(created))
	}

	// Validation: both or neither proof, unknown and unheld permissions, bad names.
	h.expect(h.send("POST", "/api/v1/pairing/claim", `{"secret":"a","code":"0123456789","device":{"name":"x"}}`, credential{}), 422, "validation_failed")
	h.expect(h.send("POST", "/api/v1/pairing/claim", `{"device":{"name":"x"}}`, credential{}), 422, "validation_failed")
	h.expect(h.send("POST", "/api/v1/pairing/secrets", `{"cap":["library:fly"]}`, cookieCredential(session)), 422, "validation_failed")
	viewer := h.addUser("fixture-viewer", user.RoleViewer)
	viewerSession := h.loginAs(viewer.Username)
	h.expect(h.send("POST", "/api/v1/pairing/secrets", `{"cap":["user:read"]}`, cookieCredential(viewerSession)), 422, "validation_failed")
	viewerPairing := h.createPairing(viewerSession, `{}`)

	// Only a browser session may create a pairing secret (x-session-only).
	w := h.send("POST", "/api/v1/api-keys", `{"name":"reader","permissions":["library:read"]}`, cookieCredential(session))
	h.expect(w, http.StatusCreated, "")
	key := decode[struct{ Secret string }](t, w).Secret
	h.expect(h.send("POST", "/api/v1/pairing/secrets", `{}`, bearer(key)), http.StatusForbidden, "forbidden")
	h.expect(h.send("POST", "/api/v1/pairing/secrets", `{}`, bearer(uncapped)), http.StatusForbidden, "forbidden")

	// A disabled creator's secret no longer pairs.
	h.expect(h.send("POST", "/api/v1/users/"+viewer.ID+"/disable", "", cookieCredential(session)), http.StatusOK, "")
	h.expect(h.send("POST", "/api/v1/pairing/claim", pairingClaimBody("secret", viewerPairing.Secret, "Phone"), credential{}), http.StatusUnauthorized, "invalid_credentials")

	// Secrets expire after 10 minutes.
	late := h.createPairing(session, `{}`)
	h.advance(remotePairingLifetime)
	h.expect(h.send("POST", "/api/v1/pairing/claim", pairingClaimBody("code", late.Code, "Late"), credential{}), http.StatusUnauthorized, "invalid_credentials")
	if denied := h.audit("pairing.claimed"); denied[len(denied)-1].Outcome != auditevent.OutcomeDenied {
		t.Fatal("denied claim not audited")
	}

	// Query-string credentials are rejected (IAM-003).
	h.expect(h.send("POST", "/api/v1/pairing/claim?access_token="+late.Secret, pairingClaimBody("secret", late.Secret, "x"), credential{}),
		http.StatusBadRequest, "query_credential_rejected")
	if n, err := h.core.store.Catalog.DeviceCredential.Query().Count(ctx); err != nil || n != 2 {
		t.Fatalf("device credentials %d %v", n, err)
	}
}

// TestRemotePairingThrottle applies the IAM-058 IP limit to pairing claims.
func TestRemotePairingThrottle(t *testing.T) {
	h := openIdentityApp(t, nil)
	pairing := h.createPairing(h.login(), `{}`)
	for range 30 {
		h.expect(h.send("POST", "/api/v1/pairing/claim", pairingClaimBody("code", "ZZZZ-ZZZZ-ZZ", "Guess"), credential{}),
			http.StatusUnauthorized, "invalid_credentials")
	}
	h.expect(h.send("POST", "/api/v1/pairing/claim", pairingClaimBody("secret", pairing.Secret, "Real"), credential{}),
		http.StatusTooManyRequests, "login_throttled")
}

// TestRemotePairingLimit bounds live secrets per user.
func TestRemotePairingLimit(t *testing.T) {
	h := openIdentityApp(t, nil)
	session := h.login()
	for range maxLivePairingSecrets {
		h.createPairing(session, `{}`)
	}
	h.expect(h.send("POST", "/api/v1/pairing/secrets", `{}`, cookieCredential(session)), http.StatusConflict, "conflict")
	h.advance(remotePairingLifetime)
	h.createPairing(session, `{}`)
}

func TestNormalisePairingCode(t *testing.T) {
	for input, want := range map[string]string{
		"ABCD-EFGH-JK": "ABCDEFGHJK", "abcd efgh jk": "ABCDEFGHJK", "OIL0-1234-56": "0110123456",
	} {
		if got, ok := normalisePairingCode(input); !ok || got != want {
			t.Errorf("normalise %q = %q %t, want %q", input, got, ok, want)
		}
	}
	for _, input := range []string{"", "ABCD", "ABCD-EFGH-JKM", "ABCD-EFGH-J!", "ABCU-EFGH-JK"} {
		if _, ok := normalisePairingCode(input); ok {
			t.Errorf("accepted %q", input)
		}
	}
}
