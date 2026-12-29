package app

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// bundledBreached is in the bundled list (internal/domain/identity/breached).
const bundledBreached = "1qaz2wsx3edc"

// fakeRange is a Pwned Passwords range endpoint that lists the suffixes of
// listed passwords and records each request.
type fakeRange struct {
	mu     sync.Mutex
	paths  []string
	status int
	listed []string
}

func (f *fakeRange) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = append(f.paths, r.URL.RequestURI())
	if f.status != 0 {
		w.WriteHeader(f.status)
		return
	}
	prefix := strings.TrimPrefix(r.URL.Path, "/range/")
	fmt.Fprint(w, "00000000000000000000000000000000000:0\r\n")
	for _, password := range f.listed {
		if p, suffix := sha1Split(password); p == prefix {
			fmt.Fprintf(w, "%s:7\r\n", suffix)
		}
	}
}

func (f *fakeRange) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func sha1Split(password string) (string, string) {
	sum := sha1.Sum([]byte(password))
	digest := strings.ToUpper(hex.EncodeToString(sum[:]))
	return digest[:5], digest[5:]
}

func passwordBody(password string) string {
	return fmt.Sprintf(`{"password":%q}`, password)
}

func TestBundledBreachedPasswordsAreRejected(t *testing.T) {
	fake := &fakeRange{}
	server := httptest.NewServer(fake)
	defer server.Close()
	h := openIdentityApp(t, nil)
	h.core.credentials.SetBreachedURLForTest(server.URL)
	owner := h.login()

	// Create, set and change all reject a bundled entry with a stable code.
	h.expect(h.send("POST", "/api/v1/users", fmt.Sprintf(`{"username":"nora","password":%q,"role":"member"}`, bundledBreached), cookieCredential(owner)), 422, "password_breached")
	id := h.createUser(owner, "nora", "member")
	h.expect(h.send("PUT", "/api/v1/users/"+id+"/password", passwordBody(bundledBreached), cookieCredential(owner)), 422, "password_breached")
	nora := h.loginAs("nora")
	h.expect(h.send("POST", "/api/v1/auth/password", fmt.Sprintf(`{"currentPassword":%q,"newPassword":%q}`, identityPassword, bundledBreached), cookieCredential(nora)), 422, "password_breached")
	// Unlisted passwords are accepted, including a case variant of an entry.
	h.expect(h.send("PUT", "/api/v1/users/"+id+"/password", passwordBody("1Qaz2wsx3edC"), cookieCredential(owner)), 204, "")
	h.expect(h.send("PUT", "/api/v1/users/"+id+"/password", passwordBody("an unlisted fixture passphrase"), cookieCredential(owner)), 204, "")

	// The online check is off by default: nothing was sent.
	settings := decode[struct {
		BreachedPasswordOnlineCheck bool
		BundledBreachedPasswords    int
		Version                     int
	}](t, h.send("GET", "/api/v1/settings/identity", "", cookieCredential(owner)))
	if settings.BreachedPasswordOnlineCheck || settings.BundledBreachedPasswords != 46296 || settings.Version != 1 {
		t.Fatalf("default identity settings = %+v", settings)
	}
	if got := fake.requests(); len(got) != 0 {
		t.Fatalf("online check sent requests while off: %v", got)
	}
}

func TestOnlineBreachedPasswordCheck(t *testing.T) {
	const listed = "an online-only breached passphrase"
	fake := &fakeRange{listed: []string{listed}}
	server := httptest.NewServer(fake)
	defer server.Close()
	h := openIdentityApp(t, nil)
	h.core.credentials.SetBreachedURLForTest(server.URL)
	owner := h.login()
	id := h.createUser(owner, "omar", "member")
	h.createUser(owner, "ada", "admin")
	admin := h.loginAs("ada")

	// Only an Owner may enable the online check; the refusal is audited.
	h.expect(h.send("PUT", "/api/v1/settings/identity", `{"breachedPasswordOnlineCheck":true}`, cookieCredential(admin)), 403, "forbidden")
	if denied := h.audit("settings:manage"); len(denied) != 1 {
		t.Fatalf("denied settings:manage rows = %d", len(denied))
	}
	// Off: the online-only entry is accepted without a request.
	h.expect(h.send("PUT", "/api/v1/users/"+id+"/password", passwordBody(listed), cookieCredential(owner)), 204, "")
	if got := fake.requests(); len(got) != 0 {
		t.Fatalf("requests while off = %v", got)
	}
	w := h.send("PUT", "/api/v1/settings/identity", `{"breachedPasswordOnlineCheck":true}`, cookieCredential(owner))
	h.expect(w, 200, "")
	if body := decode[struct {
		BreachedPasswordOnlineCheck bool
		Version                     int
	}](t, w); !body.BreachedPasswordOnlineCheck || body.Version != 1 {
		t.Fatalf("saved identity settings = %+v", body)
	}
	if updated := h.audit("identity_settings.updated"); len(updated) != 1 || updated[0].ActorUserID == "" {
		t.Fatalf("identity_settings.updated rows = %+v", updated)
	}

	// On: a hit is rejected, a miss is accepted, and each request carries only
	// the five-character prefix.
	h.expect(h.send("PUT", "/api/v1/users/"+id+"/password", passwordBody(listed), cookieCredential(owner)), 422, "password_breached")
	const unlisted = "a passphrase the range omits"
	h.expect(h.send("PUT", "/api/v1/users/"+id+"/password", passwordBody(unlisted), cookieCredential(owner)), 204, "")
	got := fake.requests()
	if len(got) != 2 {
		t.Fatalf("online requests = %v", got)
	}
	for i, password := range []string{listed, unlisted} {
		prefix, suffix := sha1Split(password)
		if got[i] != "/range/"+prefix || strings.Contains(strings.ToUpper(got[i]), suffix[:4]) {
			t.Fatalf("request %d = %q, want /range/%s", i, got[i], prefix)
		}
	}
	// A bundled entry is rejected without asking the range API.
	h.expect(h.send("PUT", "/api/v1/users/"+id+"/password", passwordBody(bundledBreached), cookieCredential(owner)), 422, "password_breached")
	if n := len(fake.requests()); n != 2 {
		t.Fatalf("bundled hit sent an online request (%d)", n)
	}
}

func TestOnlineBreachedPasswordFailureFallsBack(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(logger)
	fake := &fakeRange{status: http.StatusServiceUnavailable}
	server := httptest.NewServer(fake)
	defer server.Close()
	h := openIdentityApp(t, nil)
	h.core.credentials.SetBreachedURLForTest(server.URL)
	owner := h.login()
	id := h.createUser(owner, "una", "member")
	h.expect(h.send("PUT", "/api/v1/settings/identity", `{"breachedPasswordOnlineCheck":true}`, cookieCredential(owner)), 200, "")

	const password = "accepted when the range api fails"
	h.expect(h.send("PUT", "/api/v1/users/"+id+"/password", passwordBody(password), cookieCredential(owner)), 204, "")
	// The bundled list still applies.
	h.expect(h.send("PUT", "/api/v1/users/"+id+"/password", passwordBody(bundledBreached), cookieCredential(owner)), 422, "password_breached")
	// An unreachable endpoint is a failure too.
	server.Close()
	h.expect(h.send("PUT", "/api/v1/users/"+id+"/password", passwordBody("also accepted when unreachable"), cookieCredential(owner)), 204, "")
	if len(fake.requests()) != 1 {
		t.Fatalf("requests = %v", fake.requests())
	}

	text := logs.String()
	if strings.Count(text, "Online breached-password check failed") != 2 || !strings.Contains(text, "HTTP 503") {
		t.Fatalf("failure logs:\n%s", text)
	}
	for _, secret := range []string{password, "also accepted when unreachable"} {
		prefix, suffix := sha1Split(secret)
		for _, value := range []string{secret, prefix, strings.ToLower(prefix), suffix, strings.ToLower(suffix)} {
			if strings.Contains(text, value) {
				t.Fatalf("logs contain %q:\n%s", value, text)
			}
		}
	}
}

func TestBootstrapOwnerPasswordIsCheckedOffline(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "owner")
	if err := os.WriteFile(file, []byte(bundledBreached+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"downloads", "library"} {
		if err := os.Mkdir(filepath.Join(base, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	_, err = Open(t.Context(), Config{
		StateDir: filepath.Join(base, "state"), DownloadDir: filepath.Join(base, "downloads"),
		LibraryDir: filepath.Join(base, "library"), IndexerOrigin: "http://127.0.0.1:1", IndexerKey: "fixture-key",
		NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader-key",
		OwnerName: "fixture-owner", OwnerPasswordFile: file,
	})
	if err == nil || !strings.Contains(err.Error(), "breached-password list") || strings.Contains(err.Error(), bundledBreached) {
		t.Fatalf("Open with a breached Owner password: %v", err)
	}
}
