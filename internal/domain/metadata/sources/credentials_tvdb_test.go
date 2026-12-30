package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/credentials"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// The TVDB client wired to the catalog-backed resolver and token store, as
// internal/app does: changing the user key or PIN drops the stored token, and
// the client's next request logs in with the new credentials instead of
// reusing the old bearer.
func TestTVDBClientFollowsCredentialChanges(t *testing.T) {
	catalog, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = catalog.Close() })
	const (
		projectKey = "synthetic-project-key-0001"
		userKey    = "synthetic-user-key-0002"
		userPIN    = "synthetic-pin-0003"
	)
	resolver := credentials.NewResolverWithProjectKeys(catalog.Catalog, func(source projectkeys.Source) (string, bool) {
		if source == projectkeys.TVDB {
			return projectKey, true
		}
		return "", false
	})

	var mu sync.Mutex
	var logins []string // "apikey/pin" per login, synthetic values only
	var bearers []string
	issued := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/v4/login":
			var payload struct{ APIKey, PIN string }
			_ = json.NewDecoder(r.Body).Decode(&payload)
			logins = append(logins, payload.APIKey+"/"+payload.PIN)
			issued = fmt.Sprintf("synthetic.bearer.%d", len(logins))
			fmt.Fprintf(w, `{"status":"success","data":{"token":%q}}`, issued)
		case "/v4/series/101/extended":
			bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			bearers = append(bearers, bearer)
			if bearer != issued {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			io.WriteString(w, `{"status":"success","data":{"id":101,"name":"Invented Series"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client, err := tvdb.New(tvdb.Config{
		Origin: server.URL,
		Credentials: func(ctx context.Context) (tvdb.Credentials, error) {
			resolved, err := resolver.TVDB(ctx)
			if errors.Is(err, credentials.ErrNoCredential) {
				return tvdb.Credentials{}, nil
			}
			return tvdb.Credentials{APIKey: resolved.APIKey, PIN: resolved.PIN}, err
		},
		Tokens: resolver.TVDBTokens(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	fetch := func() {
		t.Helper()
		if _, err := client.SeriesExtended(t.Context(), 101); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	fetch()
	fetch() // the stored token is reused
	if err := credentials.SetUser(ctx, catalog.Catalog, projectkeys.TVDB, credentials.KindAPIKey, userKey); err != nil {
		t.Fatal(err)
	}
	fetch()
	if err := credentials.SetUser(ctx, catalog.Catalog, projectkeys.TVDB, credentials.KindPIN, userPIN); err != nil {
		t.Fatal(err)
	}
	fetch()
	if _, err := credentials.DeleteUser(ctx, catalog.Catalog, projectkeys.TVDB, credentials.KindAPIKey); err != nil {
		t.Fatal(err)
	}
	fetch()

	mu.Lock()
	defer mu.Unlock()
	want := []string{projectKey + "/", userKey + "/", userKey + "/" + userPIN, projectKey + "/" + userPIN}
	if strings.Join(logins, ",") != strings.Join(want, ",") {
		t.Fatalf("logins = %d, want one per credential change (%d)", len(logins), len(want))
	}
	// Every request carried the token of the credentials current at the time.
	wantBearers := []string{"synthetic.bearer.1", "synthetic.bearer.1", "synthetic.bearer.2", "synthetic.bearer.3", "synthetic.bearer.4"}
	if strings.Join(bearers, ",") != strings.Join(wantBearers, ",") {
		t.Fatalf("bearers = %v", bearers)
	}
}
