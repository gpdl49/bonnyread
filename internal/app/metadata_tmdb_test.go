package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/sources"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// fakeTMDb answers /3/authentication, accepting one bearer token.
type fakeTMDb struct {
	mu     sync.Mutex
	accept string
	calls  int
}

func (f *fakeTMDb) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/3/authentication" || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	f.mu.Lock()
	f.calls++
	accept := f.accept
	f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+accept {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"success":false,"status_code":7}`))
		return
	}
	_, _ = w.Write([]byte(`{"success":true}`))
}

func (f *fakeTMDb) seen() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func TestMetadataTMDbCredentialTest(t *testing.T) {
	checkPlatformEngines(t, checkMetadataTMDbCredentialTest)
}

func checkMetadataTMDbCredentialTest(t *testing.T, database store.DatabaseConfig) {
	// Synthetic values only.
	const goodToken = "synthetic-tmdb-accepted-token"
	const badToken = "synthetic-tmdb-rejected-token"
	fake := &fakeTMDb{accept: goodToken}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		config.TMDbOrigin = server.URL
	})
	h.login()
	h.addUser("ada", user.RoleAdmin)
	admin := cookieCredential(h.loginAs("ada"))

	test := func(want gen.MetadataCredentialTestOutcome, origin gen.MetadataCredentialOrigin) {
		t.Helper()
		w := h.send("POST", "/api/v1/metadata/credentials/tmdb/test", "", admin)
		h.expect(w, 200, "")
		for _, secret := range []string{goodToken, badToken} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatal("response contains a credential value")
			}
		}
		body := decode[gen.MetadataCredentialTest](t, w)
		if body.Source != gen.Tmdb || body.Outcome != want || body.Origin != origin {
			t.Fatalf("tmdb test = %+v, want %s via %s", body, want, origin)
		}
	}
	degraded := func() bool {
		t.Helper()
		w := h.send("GET", "/api/v1/health", "", admin)
		h.expect(w, 200, "")
		for _, issue := range decode[gen.HealthIssueList](t, w).Issues {
			if issue.Code == sources.CodeSourceDegraded && issue.Subject == "tmdb" {
				return true
			}
		}
		return false
	}
	setToken := func(token string) {
		t.Helper()
		h.expect(h.send("PUT", "/api/v1/metadata/credentials/tmdb/api-key", `{"secret":"`+token+`"}`, admin), 200, "")
	}

	// The test build has no project keys: nothing is sent.
	test(gen.MetadataTestNotConfigured, gen.MetadataCredentialOriginNone)
	if fake.seen() != 0 {
		t.Fatal("a test without a credential contacted TMDb")
	}

	setToken(badToken)
	test(gen.MetadataTestRejected, gen.MetadataCredentialOriginUser)
	if !degraded() {
		t.Fatal("a rejected TMDb token raised no degraded-source issue")
	}

	setToken(goodToken)
	test(gen.MetadataTestOk, gen.MetadataCredentialOriginUser)
	if degraded() {
		t.Fatal("a passing TMDb test left the degraded-source issue open")
	}

	// TMDb down: inconclusive, nothing stored.
	server.Close()
	test(gen.MetadataTestUnreachable, gen.MetadataCredentialOriginUser)
}
