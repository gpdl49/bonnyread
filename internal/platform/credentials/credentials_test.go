package credentials

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/credential"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// Synthetic values only; none is a real key.
const (
	projectKey = "synthetic-project-key-0001"
	userKey    = "synthetic-user-key-0002"
	userPIN    = "synthetic-pin-0003"
	tokenA     = "synthetic.bearer.token-A"
	tokenB     = "synthetic.bearer.token-B"
)

func TestConformanceSQLite(t *testing.T) {
	catalog, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = catalog.Close() })
	conformance(t, catalog)
}

func TestConformancePostgres(t *testing.T) {
	catalog, err := store.OpenConfigured(t.Context(), t.TempDir(), store.PostgreSQL(storetest.PostgresDSN(t)), store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = catalog.Close() })
	conformance(t, catalog)
}

func newResolver(catalog *store.Store, project string) *Resolver {
	resolver := NewResolver(catalog.Catalog)
	resolver.project = func(source projectkeys.Source) (string, bool) {
		if source == projectkeys.TVDB && project != "" {
			return project, true
		}
		return "", false
	}
	return resolver
}

func conformance(t *testing.T, catalog *store.Store) {
	ctx := t.Context()
	client := catalog.Catalog
	none := newResolver(catalog, "")
	withProject := newResolver(catalog, projectKey)

	t.Run("resolution order", func(t *testing.T) {
		if _, err := none.TVDB(ctx); !errors.Is(err, ErrNoCredential) {
			t.Fatalf("no credential: err = %v", err)
		}
		status, err := none.Status(ctx, projectkeys.TVDB)
		if err != nil || status != (Status{Source: projectkeys.TVDB, Validation: ValidationUnknown}) {
			t.Fatalf("empty status = %+v, %v", status, err)
		}
		got, err := withProject.TVDB(ctx)
		if err != nil || got != (TVDB{APIKey: projectKey, Origin: OriginProject}) {
			t.Fatal("project key not resolved")
		}
		if err := SetUser(ctx, client, projectkeys.TVDB, KindAPIKey, userKey); err != nil {
			t.Fatal(err)
		}
		if err := SetUser(ctx, client, projectkeys.TVDB, KindPIN, userPIN); err != nil {
			t.Fatal(err)
		}
		got, err = withProject.TVDB(ctx)
		if err != nil || got != (TVDB{APIKey: userKey, PIN: userPIN, Origin: OriginUser}) {
			t.Fatal("user key does not override the project key")
		}
		status, err = withProject.Status(ctx, projectkeys.TVDB)
		if err != nil || status != (Status{Source: projectkeys.TVDB, ProjectKey: true, UserKey: true, PIN: true, Origin: OriginUser, Validation: ValidationUnknown}) {
			t.Fatalf("status = %+v, %v", status, err)
		}
		if removed, err := DeleteUser(ctx, client, projectkeys.TVDB, KindAPIKey); err != nil || !removed {
			t.Fatalf("delete user key = %t, %v", removed, err)
		}
		if removed, err := DeleteUser(ctx, client, projectkeys.TVDB, KindAPIKey); err != nil || removed {
			t.Fatalf("second delete = %t, %v", removed, err)
		}
		got, err = withProject.TVDB(ctx)
		if err != nil || got != (TVDB{APIKey: projectKey, PIN: userPIN, Origin: OriginProject}) {
			t.Fatal("the PIN must apply to the project key once the override is removed")
		}
		if _, err := DeleteUser(ctx, client, projectkeys.TVDB, KindPIN); err != nil {
			t.Fatal(err)
		}
		// TMDb has no PIN, and unknown sources have no slots.
		if err := SetUser(ctx, client, projectkeys.TMDb, KindPIN, userPIN); !errors.Is(err, ErrUnsupportedKind) {
			t.Fatalf("TMDb PIN: err = %v", err)
		}
		if err := SetUser(ctx, client, "stashdb", KindAPIKey, userKey); !errors.Is(err, ErrUnknownSource) {
			t.Fatalf("unknown source: err = %v", err)
		}
		if err := SetUser(ctx, client, projectkeys.TVDB, KindToken, tokenA); !errors.Is(err, ErrUnsupportedKind) {
			t.Fatalf("operator-set token: err = %v", err)
		}
		for _, bad := range []string{"", "line\nbreak", strings.Repeat("k", MaxSecretLength+1)} {
			if err := SetUser(ctx, client, projectkeys.TVDB, KindAPIKey, bad); !errors.Is(err, ErrInvalidSecret) {
				t.Fatalf("invalid secret accepted: %v", err)
			}
		}
	})

	t.Run("token store", func(t *testing.T) {
		tokens := withProject.TVDBTokens()
		if _, _, ok, err := tokens.Token(ctx); ok || err != nil {
			t.Fatalf("empty store: ok=%t err=%v", ok, err)
		}
		if err := none.TVDBTokens().SaveToken(ctx, tokenA, time.Now()); !errors.Is(err, ErrNoCredential) {
			t.Fatalf("save without credential: err = %v", err)
		}
		expires := time.Date(2027, 1, 16, 12, 30, 45, 0, time.UTC)
		if err := tokens.SaveToken(ctx, tokenA, expires); err != nil {
			t.Fatal(err)
		}
		token, at, ok, err := tokens.Token(ctx)
		if err != nil || !ok || token != tokenA || !at.Equal(expires) {
			t.Fatalf("project token round trip: ok=%t at=%v err=%v", ok, at, err)
		}
		// Replace in place: one row per origin.
		later := expires.Add(24 * time.Hour)
		if err := tokens.SaveToken(ctx, tokenB, later); err != nil {
			t.Fatal(err)
		}
		token, at, ok, err = tokens.Token(ctx)
		if err != nil || !ok || token != tokenB || !at.Equal(later) {
			t.Fatal("token not replaced")
		}
		if count := client.Credential.Query().Where(credential.KindEQ(credential.KindToken)).CountX(ctx); count != 1 {
			t.Fatalf("token rows = %d", count)
		}
		// A user key moves resolution to the user origin and drops tokens
		// issued for the previous credentials.
		if err := SetUser(ctx, client, projectkeys.TVDB, KindAPIKey, userKey); err != nil {
			t.Fatal(err)
		}
		if _, _, ok, err := tokens.Token(ctx); ok || err != nil {
			t.Fatalf("stale token after override: ok=%t err=%v", ok, err)
		}
		if err := tokens.SaveToken(ctx, tokenA, time.Time{}); err != nil {
			t.Fatal(err)
		}
		token, at, ok, err = tokens.Token(ctx)
		if err != nil || !ok || token != tokenA || !at.IsZero() {
			t.Fatal("user-origin token without expiry did not round trip")
		}
		row := client.Credential.Query().Where(credential.KindEQ(credential.KindToken)).OnlyX(ctx)
		if row.Origin != credential.OriginUser || row.Source != "tvdb" || row.ExpiresAt != nil {
			t.Fatalf("token row origin=%s source=%s", row.Origin, row.Source)
		}
		// Changing the PIN invalidates the token too.
		if err := SetUser(ctx, client, projectkeys.TVDB, KindPIN, userPIN); err != nil {
			t.Fatal(err)
		}
		if _, _, ok, _ := tokens.Token(ctx); ok {
			t.Fatal("token survived a PIN change")
		}
		if err := tokens.SaveToken(ctx, "", expires); !errors.Is(err, ErrInvalidSecret) {
			t.Fatalf("empty token: err = %v", err)
		}
		for _, kind := range []Kind{KindAPIKey, KindPIN} {
			if _, err := DeleteUser(ctx, client, projectkeys.TVDB, kind); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("validation status", func(t *testing.T) {
		validation(t, catalog)
	})

	t.Run("concurrent first save", func(t *testing.T) {
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for i := range 8 {
			wg.Go(func() {
				errs <- SetUser(ctx, client, projectkeys.TMDb, KindAPIKey, fmt.Sprintf("synthetic-race-key-%d", i))
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		if count := client.Credential.Query().Where(credential.SourceEQ("tmdb")).CountX(ctx); count != 1 {
			t.Fatalf("rows after racing saves = %d", count)
		}
	})
}

func TestValuesNeverFormat(t *testing.T) {
	values := []any{
		TVDB{APIKey: userKey, PIN: userPIN, Origin: OriginUser},
		APIKey{Key: userKey, Origin: OriginUser},
	}
	for _, value := range values {
		var logged strings.Builder
		slog.New(slog.NewTextHandler(&logged, nil)).Info("resolved", "credential", value)
		for _, text := range []string{fmt.Sprint(value), fmt.Sprintf("%v %+v %#v %s %q", value, value, value, value, value), logged.String()} {
			if strings.Contains(text, userKey) || strings.Contains(text, userPIN) {
				t.Fatalf("%T formats a secret", value)
			}
		}
	}
}

func TestResolvedValuesAreRedacted(t *testing.T) {
	catalog, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = catalog.Close() })
	resolver := newResolver(catalog, projectKey)
	if _, err := resolver.TVDB(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := metrics.Secrets.String("leaked " + projectKey); strings.Contains(got, projectKey) {
		t.Fatal("resolved project key is not in the redaction set")
	}
}
