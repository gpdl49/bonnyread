//go:build linux || darwin

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/localpeer"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

const (
	localPairPath     = "/api/v1/local/pair"
	localCompletePath = localPairPath + "/complete"
)

func unownedConfig(t *testing.T, database store.DatabaseConfig) Config {
	t.Helper()
	cfg := identityConfig(t)
	cfg.OwnerName, cfg.OwnerPasswordFile, cfg.LocalPairing = "", "", true
	cfg.Database, cfg.NodeID = database, t.Name()
	return cfg
}

func openLocalTestApp(t *testing.T, cfg Config) *App {
	t.Helper()
	core, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.Close() })
	return core
}

func localTestClient(t *testing.T, core *App) *http.Client {
	t.Helper()
	// Keep the socket path short for sockaddr_un and free of symlinks for
	// the endpoint's ancestor ownership check.
	parent := ""
	if runtime.GOOS == "linux" {
		parent = "/dev/shm"
	}
	dir, err := os.MkdirTemp(parent, "br-pair-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	group, err := user.LookupGroupId(strconv.Itoa(os.Getegid()))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "run", "br.sock")
	endpoint, err := localpeer.Listen(path, group.Name, nil, httpapi.NewLocalPairingHandler(core))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- endpoint.Serve() }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		if err := endpoint.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return &http.Client{Transport: transport, Timeout: 20 * time.Second}
}

func localJSON(ctx context.Context, client *http.Client, path string, input any) (int, []byte, error) {
	method := http.MethodGet
	var data []byte
	if input != nil {
		var err error
		data, err = json.Marshal(input)
		if err != nil {
			return 0, nil, err
		}
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://bonnyread"+path, bytes.NewReader(data))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Remote-User", "forged-owner")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, body, err
}

func requireLocalResult(t *testing.T, client *http.Client, path string, input any, want int) httpapi.LocalPairResult {
	t.Helper()
	status, body, err := localJSON(t.Context(), client, path, input)
	if err != nil || status != want {
		t.Fatalf("%s returned %d, want %d, error=%v", path, status, want, err)
	}
	var result httpapi.LocalPairResult
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func beginTestPair(t *testing.T, client *http.Client, device httpapi.LocalDevice) string {
	t.Helper()
	result := requireLocalResult(t, client, localPairPath, map[string]any{"device": device}, 200)
	if result.Step != "create-owner" || result.PairingID == "" {
		t.Fatal("missing first-Owner authorization")
	}
	return result.PairingID
}

func TestLocalPairingConcurrentFirstOwner(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		cfg := unownedConfig(t, database)
		first := openLocalTestApp(t, cfg)
		firstClient := localTestClient(t, first)
		second, secondClient := first, firstClient
		if database.IsPostgres() {
			cfg.StateDir, cfg.NodeID = t.TempDir(), "pairing-second"
			second = openLocalTestApp(t, cfg)
			secondClient = localTestClient(t, second)
		}
		device := httpapi.LocalDevice{Name: "Test desktop"}
		firstID := beginTestPair(t, firstClient, device)
		secondID := beginTestPair(t, secondClient, device)

		start := make(chan struct{})
		type completion struct {
			status int
			body   []byte
			err    error
		}
		results := make(chan completion, 3)
		complete := func(client *http.Client, id, name string) {
			<-start
			input := httpapi.LocalPairComplete{PairingID: id, Username: name, Password: identityPassword, Device: device}
			status, body, err := localJSON(t.Context(), client, localCompletePath, input)
			results <- completion{status, body, err}
		}
		go complete(firstClient, firstID, "owner-one")
		go complete(firstClient, firstID, "owner-replay")
		go complete(secondClient, secondID, "owner-two")
		close(start)

		var token string
		counts := map[int]int{}
		for range 3 {
			result := <-results
			if result.err != nil {
				t.Fatal(result.err)
			}
			counts[result.status]++
			if result.status == 200 {
				var body httpapi.LocalPairResult
				if err := json.Unmarshal(result.body, &body); err != nil {
					t.Fatal(err)
				}
				token = body.DeviceCredential
			}
		}
		if counts[200] != 1 || counts[401] != 1 || counts[409] != 1 || !strings.HasPrefix(token, "brd_") {
			t.Fatalf("unexpected concurrent statuses %v", counts)
		}
		owner, err := first.store.Catalog.User.Query().Only(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		row, err := first.store.Catalog.DeviceCredential.Query().Only(t.Context())
		_, secret, valid := identity.ParseBearer(token, devicePrefix)
		if err != nil || !valid || row.UserID != owner.ID || !bytes.Equal(row.SecretHash, identity.BearerSecretHash(secret)) {
			t.Fatalf("device credential verifier or ownership did not persist: %v", err)
		}
		assignment, err := first.store.Catalog.RoleAssignment.Query().Only(t.Context())
		if err != nil || assignment.Role != "owner" || len(assignment.Kinds) != 0 {
			t.Fatalf("missing all-kinds Owner assignment: %v", err)
		}
		for _, action := range []string{"user.created", "pairing.claimed"} {
			n, err := first.store.Catalog.AuditEvent.Query().Where(auditevent.ActionEQ(action)).Count(t.Context())
			if err != nil || n != 1 {
				t.Fatalf("%s: count=%d error=%v", action, n, err)
			}
		}
		principal, err := second.Authenticate(t.Context(), access.CredentialDevice, token)
		if err != nil || principal.UserID != owner.ID || !principal.Can("user:create") {
			t.Fatalf("issued device did not resolve to Owner: %v", err)
		}
	})
}

func TestLocalPairingListenerAndDeviceLifecycle(t *testing.T) {
	cfg := unownedConfig(t, store.DatabaseConfig{})
	core := openLocalTestApp(t, cfg)
	client := localTestClient(t, core)
	public, err := httpapi.New(core, identityOrigin)
	if err != nil {
		t.Fatal(err)
	}
	tcp := httptest.NewServer(public)
	defer tcp.Close()
	for _, path := range []string{localPairPath, localCompletePath} {
		req, err := http.NewRequest(http.MethodPost, tcp.URL+path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", identityOrigin)
		resp, err := tcp.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("public %s returned %d", path, resp.StatusCode)
		}
	}

	status, body, err := localJSON(t.Context(), client, "/api/v1/meta", nil)
	if err != nil || status != 200 || !bytes.Contains(body, []byte(`"setupComplete":false`)) || !bytes.Contains(body, []byte(`"httpUrls"`)) {
		t.Fatalf("local discovery returned %d, error=%v", status, err)
	}
	requireLocalResult(t, client, "/api/v1/users", nil, 404)
	status, body, err = localJSON(t.Context(), client, localPairPath+"?token=test", map[string]any{})
	if err != nil || status != 400 || !bytes.Contains(body, []byte("query_credential_rejected")) {
		t.Fatalf("query credential returned %d, error=%v", status, err)
	}
	status, _, err = localJSON(t.Context(), client, localPairPath, map[string]any{"device": httpapi.LocalDevice{Name: "test"}, "uid": 0})
	if err != nil || status != 400 {
		t.Fatalf("body peer credential returned %d, error=%v", status, err)
	}

	device := httpapi.LocalDevice{Name: "First desktop"}
	input := httpapi.LocalPairComplete{Username: "paired-owner", Password: identityPassword, Device: device}
	input.PairingID = beginTestPair(t, client, device)
	completed := requireLocalResult(t, client, localCompletePath, input, 200)
	if !strings.HasPrefix(completed.DeviceCredential, "brd_") {
		t.Fatal("missing device credential")
	}
	request := func(header, token string, expected int) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, tcp.URL+"/api/v1/users", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(header, token)
		resp, err := tcp.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != expected {
			t.Fatalf("%s authenticated with status %d, want %d", header, resp.StatusCode, expected)
		}
	}
	request("Authorization", "Bearer "+completed.DeviceCredential, 200)
	request("X-Api-Key", completed.DeviceCredential, 401)

	links, err := core.store.Catalog.LocalOSIdentity.Query().Count(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	next := requireLocalResult(t, client, localPairPath, map[string]any{"device": device}, 200)
	if os.Geteuid() == 0 {
		if links != 0 || next.Step != "sign-in" {
			t.Fatal("root gained a persistent local OS link")
		}
	} else {
		if links != 1 || !strings.HasPrefix(next.DeviceCredential, "brd_") {
			t.Fatal("linked OS account could not pair a later device")
		}
		if err := core.store.Catalog.User.Update().SetAllowLocalPairing(false).Exec(t.Context()); err != nil {
			t.Fatal(err)
		}
		next = requireLocalResult(t, client, localPairPath, map[string]any{"device": device}, 200)
		if next.Step != "sign-in" || next.DeviceCredential != "" {
			t.Fatal("disabled local pairing issued a device")
		}
	}
	// A password change must revoke issued devices, including the first one.
	login, err := core.Login(t.Context(), input.Username, identityPassword)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := core.Authenticate(t.Context(), access.CredentialSession, login.Token)
	if err != nil || !principal.Authenticated() {
		t.Fatalf("paired Owner could not sign in with its password: %v", err)
	}
	if err := core.ChangePassword(httpapi.WithPrincipal(t.Context(), principal), identityPassword, "fixture replacement password"); err != nil {
		t.Fatal(err)
	}
	request("Authorization", "Bearer "+completed.DeviceCredential, 401)

	misMounted := httptest.NewRecorder()
	httpapi.NewLocalPairingHandler(core).ServeHTTP(misMounted, httptest.NewRequest(http.MethodGet, "/api/v1/meta", nil))
	if misMounted.Code != 403 || !strings.Contains(misMounted.Body.String(), "local_peer_not_allowed") {
		t.Fatal("requests without kernel metadata bypassed the local peer check")
	}
	if n, err := core.store.Catalog.AuditEvent.Query().Where(auditevent.ActionEQ("pairing.denied")).Count(t.Context()); err != nil || n != 1 {
		t.Fatalf("expected one denied-peer audit record, got %d, error=%v", n, err)
	}
}

func TestLocalPairingTOTPAtomicity(t *testing.T) {
	cfg := unownedConfig(t, store.DatabaseConfig{})
	cfg.ListenAddress = "0.0.0.0:7979"
	core := openLocalTestApp(t, cfg)
	now := time.Now().UTC()
	core.now = func() time.Time { return now }
	client := localTestClient(t, core)
	device := httpapi.LocalDevice{Name: "Desktop"}
	input := httpapi.LocalPairComplete{Username: "paired-owner", Password: identityPassword, Device: device}
	input.PairingID = beginTestPair(t, client, device)
	requireLocalResult(t, client, localCompletePath, input, 422)

	secret := bytes.Repeat([]byte{42}, totpSecretBytes)
	input.TOTP = &httpapi.LocalTOTP{Secret: base32NoPad.EncodeToString(secret), Code: "invalid"}
	requireLocalResult(t, client, localCompletePath, input, 422)
	if exists, err := core.store.Catalog.User.Query().Exist(t.Context()); err != nil || exists {
		t.Fatalf("failed TOTP left an Owner: %t, %v", exists, err)
	}
	input.TOTP.Code = hotp(secret, uint64(totpStep(now)), totpDigits)
	requireLocalResult(t, client, localCompletePath, input, 401)
	input.PairingID = beginTestPair(t, client, device)
	result := requireLocalResult(t, client, localCompletePath, input, 200)
	if len(result.RecoveryCodes) != recoveryCodeCount {
		t.Fatal("expected one-time recovery codes after enrolling TOTP")
	}
	res, err := core.Authenticate(t.Context(), access.CredentialDevice, result.DeviceCredential)
	if err != nil || !res.Authenticated() || res.TOTPEnrolmentRequired {
		t.Fatalf("confirmed TOTP was not accepted for the device: %v", err)
	}
}

func TestLocalPairingAuthorizationBindingAndExpiry(t *testing.T) {
	var state localPairingState
	now := time.Now()
	device := httpapi.LocalDevice{Name: "test-device"}
	pair, err := state.begin("peer-a", device, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		subject string
		device  httpapi.LocalDevice
		now     time.Time
	}{
		{"peer-b", device, now},
		{"peer-a", httpapi.LocalDevice{Name: "other"}, now},
		{"peer-a", device, now.Add(localPairingLifetime)},
	} {
		if _, err := state.claim(pair.PairingID, tc.subject, tc.device, tc.now); err == nil {
			t.Fatal("accepted authorization with a mismatched peer, device or time")
		}
	}
	var wait sync.WaitGroup
	results := make(chan error, 16)
	for range cap(results) {
		wait.Go(func() {
			_, err := state.claim(pair.PairingID, "peer-a", device, now.Add(localPairingLifetime-time.Nanosecond))
			results <- err
		})
	}
	wait.Wait()
	close(results)
	claims := 0
	for err := range results {
		if err == nil {
			claims++
		}
	}
	if claims != 1 {
		t.Fatalf("authorization was consumed %d times", claims)
	}
}

// TestLocalSetupURL serves `bonnyread setup-url` (API-094) over the local
// endpoint: the test process is the service account, so it may mint a URL
// until an Owner exists.
func TestLocalSetupURL(t *testing.T) {
	cfg := unownedConfig(t, store.DatabaseConfig{})
	core := openLocalTestApp(t, cfg)
	client := localTestClient(t, core)
	status, body, err := localJSON(t.Context(), client, "/api/v1/local/setup-url", struct{}{})
	if err != nil || status != 400 {
		t.Fatalf("setup-url with a body: %d %s %v", status, body, err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://bonnyread/api/v1/local/setup-url", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var result httpapi.LocalSetupURL
	err = json.NewDecoder(resp.Body).Decode(&result)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != 200 || !strings.HasPrefix(result.URL, core.localHTTPURL+"/setup#t=") {
		t.Fatalf("setup-url: %d %+v %v", resp.StatusCode, result, err)
	}
	secret := strings.TrimPrefix(result.URL, core.localHTTPURL+"/setup#t=")
	token, _, err := core.ClaimSetup(t.Context(), secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.CompleteSetup(t.Context(), token, "cli-owner", "fixture testing password"); err != nil {
		t.Fatal(err)
	}
	req, _ = http.NewRequestWithContext(t.Context(), http.MethodPost, "http://bonnyread/api/v1/local/setup-url", http.NoBody)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("setup-url after setup: %d", resp.StatusCode)
	}
}
