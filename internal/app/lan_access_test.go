package app

import (
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/lan"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// fakeLAN stands in for the listener manager.
type fakeLAN struct {
	mu       sync.Mutex
	status   lan.Status
	failBind bool
	calls    int
}

func (f *fakeLAN) Status() lan.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

func (f *fakeLAN) SetLAN(enabled bool) (lan.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.failBind {
		return f.status, lan.ErrBind
	}
	f.status.Enabled = enabled
	f.status.URLs = []string{identityOrigin}
	f.status.Fingerprint = ""
	f.status.Advertising = enabled
	if enabled {
		f.status.URLs = append(f.status.URLs, "https://192.0.2.10:7979")
		f.status.Fingerprint = strings.Repeat("ab", 32)
	}
	return f.status, nil
}

func TestLANAccess(t *testing.T) {
	checkPlatformEngines(t, testLANAccess)
}

func testLANAccess(t *testing.T, database store.DatabaseConfig) {
	h := openIdentityApp(t, func(c *Config) { c.Database = database })
	h.rotatePeers = true
	fake := &fakeLAN{status: lan.Status{Available: true, Port: 7979, URLs: []string{identityOrigin}}}
	h.core.AttachLAN(fake)
	owner := h.login()
	h.createUser(owner, "ada", "admin")
	admin := h.loginAs("ada")

	got := decode[struct {
		Available, Enabled, Advertising bool
		Urls                            []string
		FirewallRuleName                string
	}](t, h.send("GET", "/api/v1/system/lan-access", "", cookieCredential(admin)))
	if !got.Available || got.Enabled || len(got.Urls) != 1 || got.FirewallRuleName != lan.FirewallRuleName {
		t.Fatalf("initial = %+v", got)
	}

	// Admins hold system:manage but only an Owner may switch it.
	h.expect(h.send("PUT", "/api/v1/system/lan-access", `{"enabled":true}`, cookieCredential(admin)), 403, "forbidden")
	// The Owner needs TOTP first (IAM-024).
	h.expect(h.send("PUT", "/api/v1/system/lan-access", `{"enabled":true}`, cookieCredential(owner)), 409, "totp_required")
	if fake.calls != 0 {
		t.Fatal("listener changed without TOTP")
	}
	h.enrol(owner)
	w := h.send("PUT", "/api/v1/system/lan-access", `{"enabled":true}`, cookieCredential(owner))
	h.expect(w, 200, "")
	on := decode[struct {
		Enabled         bool
		CertFingerprint string
		Urls            []string
	}](t, w)
	if !on.Enabled || on.CertFingerprint != strings.Repeat("ab", 32) || len(on.Urls) != 2 {
		t.Fatalf("enabled = %+v", on)
	}
	if rows := h.audit("lan_access.enabled"); len(rows) != 1 || rows[0].ActorUserID == "" {
		t.Fatalf("lan_access.enabled rows = %d", len(rows))
	}
	// The server is no longer loopback-only: the admin without TOTP must
	// enrol at the next sign-in.
	if h.core.serverLoopbackOnly() {
		t.Fatal("still loopback-only with LAN access on")
	}
	w = h.send("POST", "/api/v1/auth/login", loginBody("ada", identityPassword), credential{})
	h.expect(w, 200, "")
	if step := decode[struct{ Step string }](t, w).Step; step != "enrol-totp" {
		t.Fatalf("admin sign-in step = %q", step)
	}

	// The pairing link and the local meta carry every URL and the pin.
	pairing := h.createPairing(owner, `{}`)
	link, err := url.Parse(pairing.Link)
	if err != nil || link.Query().Get("u") != identityOrigin+",https://192.0.2.10:7979" || link.Query().Get("fp") != strings.Repeat("ab", 32) {
		t.Fatalf("pairing link = %s", pairing.Link)
	}
	meta, err := h.core.LocalMeta(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	local := meta.(map[string]any)["local"].(map[string]any)
	if local["certFingerprint"] != strings.Repeat("ab", 32) || len(local["httpUrls"].([]string)) != 2 {
		t.Fatalf("local meta = %v", local)
	}

	// Disabling needs no TOTP check and is audited.
	h.expect(h.send("PUT", "/api/v1/system/lan-access", `{"enabled":false}`, cookieCredential(owner)), 200, "")
	if rows := h.audit("lan_access.disabled"); len(rows) != 1 {
		t.Fatalf("lan_access.disabled rows = %d", len(rows))
	}
	if !h.core.serverLoopbackOnly() {
		t.Fatal("not loopback-only after disabling")
	}

	// A port that cannot be bound is a conflict and nothing is audited.
	fake.failBind = true
	h.expect(h.send("PUT", "/api/v1/system/lan-access", `{"enabled":true}`, cookieCredential(owner)), 409, "conflict")
	if rows := h.audit("lan_access.enabled"); len(rows) != 1 {
		t.Fatalf("failed bind audited: %d rows", len(rows))
	}

	// A deployment-managed listener refuses the switch.
	fake.failBind = false
	fake.status.Available = false
	h.expect(h.send("PUT", "/api/v1/system/lan-access", `{"enabled":true}`, cookieCredential(owner)), 409, "conflict")
}
