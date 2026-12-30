package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/sources"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	entcredential "github.com/gpdl49/bonnyread/internal/platform/store/ent/credential"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// fakeTVDB serves an invented /v4/login: it accepts one API key and
// answers otherwise with the configured status.
type fakeTVDB struct {
	mu      sync.Mutex
	accept  string
	status  int // forced login status; 0 serves normally
	logins  int
	lastPIN string
}

func (f *fakeTVDB) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v4/login" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var payload struct {
		APIKey string `json:"apikey"`
		PIN    string `json:"pin"`
	}
	_ = json.NewDecoder(r.Body).Decode(&payload)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logins++
	f.lastPIN = payload.PIN
	switch {
	case f.status != 0:
		w.WriteHeader(f.status)
	case payload.APIKey != f.accept:
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"status":"failure","message":"Unauthorized"}`)
	default:
		fmt.Fprintf(w, `{"status":"success","data":{"token":"synthetic.tvdb.session.%d"}}`, f.logins)
	}
}

func (f *fakeTVDB) seen() (int, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.logins, f.lastPIN
}

func (f *fakeTVDB) set(accept string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accept, f.status = accept, status
}

func TestMetadataCredentialTest(t *testing.T) {
	checkPlatformEngines(t, checkMetadataCredentialTest)
}

func checkMetadataCredentialTest(t *testing.T, database store.DatabaseConfig) {
	// Synthetic values only.
	const goodKey = "synthetic-tvdb-accepted-key"
	const badKey = "synthetic-tvdb-rejected-key"
	const pin = "synthetic-tvdb-pin"

	fake := &fakeTVDB{accept: goodKey}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		config.TVDBOrigin = server.URL
	})
	h.login()
	h.addUser("ada", user.RoleAdmin)
	h.addUser("max", user.RoleManager)
	admin := cookieCredential(h.loginAs("ada"))
	manager := cookieCredential(h.loginAs("max"))

	noSecrets := func(body string) {
		t.Helper()
		for _, secret := range []string{goodKey, badKey, pin, "synthetic.tvdb.session"} {
			if strings.Contains(body, secret) {
				t.Fatal("response contains a credential value")
			}
		}
	}
	test := func(source string, wantOutcome gen.MetadataCredentialTestOutcome, wantOrigin gen.MetadataCredentialOrigin) gen.MetadataCredentialTest {
		t.Helper()
		before := time.Now().Add(-time.Second)
		w := h.send("POST", "/api/v1/metadata/credentials/"+source+"/test", "", admin)
		h.expect(w, 200, "")
		noSecrets(w.Body.String())
		body := decode[gen.MetadataCredentialTest](t, w)
		if string(body.Source) != source || body.Outcome != wantOutcome || body.Origin != wantOrigin ||
			body.CheckedAt.Before(before) || body.CheckedAt.After(time.Now().Add(time.Second)) {
			t.Fatalf("test %s = %+v, want %s via %s", source, body, wantOutcome, wantOrigin)
		}
		return body
	}
	stored := func() gen.MetadataSourceCredentials {
		t.Helper()
		w := h.send("GET", "/api/v1/metadata/credentials", "", admin)
		h.expect(w, 200, "")
		noSecrets(w.Body.String())
		for _, source := range decode[gen.MetadataCredentials](t, w).Sources {
			if source.Source == gen.Tvdb {
				return source
			}
		}
		t.Fatal("no TVDB entry")
		return gen.MetadataSourceCredentials{}
	}
	degraded := func() []gen.HealthIssue {
		t.Helper()
		w := h.send("GET", "/api/v1/health", "", admin)
		h.expect(w, 200, "")
		var issues []gen.HealthIssue
		for _, issue := range decode[gen.HealthIssueList](t, w).Issues {
			if issue.Code == sources.CodeSourceDegraded {
				issues = append(issues, issue)
			}
		}
		return issues
	}
	setKey := func(key string) {
		t.Helper()
		h.expect(h.send("PUT", "/api/v1/metadata/credentials/tvdb/api-key", `{"secret":"`+key+`"}`, admin), 200, "")
	}

	// Permission: credential:update. Managers lack it.
	h.expect(h.send("POST", "/api/v1/metadata/credentials/tvdb/test", "", manager), 403, "forbidden")

	// No credential resolves (the test build has no project keys): nothing
	// is sent and nothing is stored.
	test("tvdb", gen.MetadataTestNotConfigured, gen.MetadataCredentialOriginNone)
	if logins, _ := fake.seen(); logins != 0 {
		t.Fatal("a test without a credential contacted TheTVDB")
	}

	h.expect(h.send("POST", "/api/v1/metadata/credentials/stashdb/test", "", admin), 400, "")

	// Rejected: stored as invalid on the user key row, health issue raised.
	setKey(badKey)
	h.expect(h.send("PUT", "/api/v1/metadata/credentials/tvdb/pin", `{"secret":"`+pin+`"}`, admin), 200, "")
	rejected := test("tvdb", gen.MetadataTestRejected, gen.MetadataCredentialOriginUser)
	if _, sent := fake.seen(); sent != pin {
		t.Fatal("the test did not send the PIN")
	}
	if got := stored(); got.Validation != gen.MetadataValidationInvalid || got.LastValidatedAt == nil ||
		!got.LastValidatedAt.Equal(rejected.CheckedAt) {
		t.Fatalf("after rejection = %+v", got)
	}
	issues := degraded()
	if len(issues) != 1 || issues[0].Subject != "tvdb" || issues[0].Severity != gen.HealthSeverity("error") ||
		issues[0].Args["source"] != "tvdb" || issues[0].Args["reason"] != "auth_failed" || issues[0].Args["origin"] != "user" {
		t.Fatalf("degraded issues = %+v", issues)
	}
	row := h.core.store.Catalog.Credential.Query().Where(entcredential.SourceEQ("tvdb"), entcredential.OriginEQ(entcredential.OriginUser),
		entcredential.KindEQ(entcredential.KindAPIKey)).OnlyX(t.Context())
	if row.Status != entcredential.StatusInvalid || row.LastValidatedAt == nil {
		t.Fatalf("user key row status = %s", row.Status)
	}
	if count := h.core.store.Catalog.Credential.Query().Where(entcredential.KindEQ(entcredential.KindToken)).CountX(t.Context()); count != 0 {
		t.Fatal("a rejected test cached a token")
	}

	// Unreachable: inconclusive, nothing stored, the issue stays.
	// 502, not 503: a 503 would start a shared cooldown (MET-083).
	fake.set(badKey, http.StatusBadGateway)
	test("tvdb", gen.MetadataTestUnreachable, gen.MetadataCredentialOriginUser)
	if got := stored(); got.Validation != gen.MetadataValidationInvalid || !got.LastValidatedAt.Equal(rejected.CheckedAt) {
		t.Fatalf("unreachable changed the stored verdict: %+v", got)
	}
	if len(degraded()) != 1 {
		t.Fatal("an inconclusive test resolved the issue")
	}

	// A new key resets the verdict, which resolves the issue.
	fake.set(goodKey, 0)
	setKey(goodKey)
	if got := stored(); got.Validation != gen.MetadataValidationUnknown || got.LastValidatedAt != nil {
		t.Fatalf("after key change = %+v", got)
	}
	if len(degraded()) != 0 {
		t.Fatal("the issue survived a key change")
	}

	// OK: stored as valid; the fresh token replaces the cache.
	ok := test("tvdb", gen.MetadataTestOk, gen.MetadataCredentialOriginUser)
	if got := stored(); got.Validation != gen.MetadataValidationValid || !got.LastValidatedAt.Equal(ok.CheckedAt) {
		t.Fatalf("after ok = %+v", got)
	}
	token, _, cached, err := h.core.Credentials().TVDBTokens().Token(t.Context())
	if err != nil || !cached || !strings.HasPrefix(token, "synthetic.tvdb.session.") {
		t.Fatal("a passing test did not cache its token")
	}

	// A rejection after success raises the issue again; a passing test then
	// resolves it.
	fake.set("synthetic-tvdb-revoked", 0)
	test("tvdb", gen.MetadataTestRejected, gen.MetadataCredentialOriginUser)
	if len(degraded()) != 1 {
		t.Fatal("no issue after the key was revoked upstream")
	}
	fake.set(goodKey, 0)
	test("tvdb", gen.MetadataTestOk, gen.MetadataCredentialOriginUser)
	if len(degraded()) != 0 {
		t.Fatal("a passing test did not resolve the issue")
	}

	// Audit rows say what was tested and the outcome, never a value.
	tested := h.audit("metadata_credential.tested")
	if len(tested) != 6 {
		t.Fatalf("tested audit rows = %d", len(tested))
	}
	for _, row := range tested {
		if row.TargetID != "tvdb:api_key" || row.ActorUserID == "" {
			t.Fatalf("audit row target %q", row.TargetID)
		}
		diff, _ := json.Marshal(row.Diff)
		noSecrets(string(diff))
		if !strings.Contains(string(diff), `"outcome"`) {
			t.Fatal("audit row lacks the outcome")
		}
	}
	if denied := h.audit("credential:update"); len(denied) != 1 {
		t.Fatalf("denied credential:update rows = %d", len(denied))
	}
}

// The project key's verdict lives on a status-only row, and only the
// credential in use can raise the issue.
func TestMetadataSourceCheckFollowsOriginInUse(t *testing.T) {
	h := openIdentityApp(t, nil)
	ctx := t.Context()
	catalog := h.core.store.Catalog
	if _, err := credentials.RecordValidation(ctx, catalog, "tvdb", credentials.OriginProject, "", credentials.ValidationInvalid, time.Now()); err != nil {
		t.Fatal(err)
	}
	check := sources.SourceCheck{Resolver: h.core.Credentials, Sources: h.core.metadataSources, Now: h.core.clock}
	// This build has no project key, so the project verdict is not in use.
	if issues, err := check.Run(ctx); err != nil || len(issues) != 0 {
		t.Fatalf("issues for an unused origin = %d, %v", len(issues), err)
	}
	if err := credentials.SetUser(ctx, catalog, "tvdb", credentials.KindAPIKey, "synthetic-user-key"); err != nil {
		t.Fatal(err)
	}
	if _, err := credentials.RecordValidation(ctx, catalog, "tvdb", credentials.OriginUser, "synthetic-user-key", credentials.ValidationInvalid, time.Now()); err != nil {
		t.Fatal(err)
	}
	issues, err := check.Run(ctx)
	if err != nil || len(issues) != 1 || issues[0].Code != sources.CodeSourceDegraded || issues[0].Subject != "tvdb" {
		t.Fatalf("issues = %+v, %v", issues, err)
	}
}

// A cooldown over an hour degrades the source on every node; a short one
// does not (MET-083, MET-098).
func TestMetadataSourceCheckReportsLongCooldown(t *testing.T) {
	h := openIdentityApp(t, nil)
	ctx := t.Context()
	check := sources.SourceCheck{Resolver: h.core.Credentials, Sources: h.core.metadataSources, Now: h.core.clock}
	h.core.metadataSources.Gate("tmdb").Throttled(ctx, time.Minute, "HTTP 429")
	if issues, err := check.Run(ctx); err != nil || len(issues) != 0 {
		t.Fatalf("issues for a short cooldown = %+v, %v", issues, err)
	}
	h.core.metadataSources.Gate("tmdb").Throttled(ctx, 3*time.Hour, "Retry-After")
	issues, err := check.Run(ctx)
	if err != nil || len(issues) != 1 || issues[0].Code != sources.CodeSourceDegraded || issues[0].Subject != "tmdb" ||
		issues[0].Args["reason"] != "cooldown" {
		t.Fatalf("issues = %+v, %v", issues, err)
	}
}
