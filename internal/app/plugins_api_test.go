package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/plugintest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestPluginAdminAPI(t *testing.T) {
	ctx := context.Background()
	var database store.DatabaseConfig
	if os.Getenv("BONNYREAD_TEST_POSTGRES_DSN") != "" {
		database = store.PostgreSQL(storetest.PostgresDSN(t))
	}
	core, config := backupAppWithDatabase(t, database)
	defer core.Close()
	session, err := core.Login(ctx, config.OwnerName, "local test owner password")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := httpapi.New(core, "http://127.0.0.1:7979")
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, path, contentType string, body []byte) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(method, path, bytes.NewReader(body))
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		r.Header.Set("Origin", "http://127.0.0.1:7979")
		r.AddCookie(&http.Cookie{Name: "__Host-br_session", Value: session.Token})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		var out map[string]any
		if w.Body.Len() > 0 && strings.HasPrefix(w.Header().Get("Content-Type"), "application/") {
			_ = json.Unmarshal(w.Body.Bytes(), &out)
		}
		return w.Code, out
	}

	signer := plugintest.NewSigner(t)
	manifest := plugintest.Manifest("example.api", "1.0.0", map[string]string{
		"quotas": `[{"name":"searches","per":"day","limit_from_setting":"search_cap"}]`,
	})
	pkg := plugintest.Package(t, manifest, plugintest.MinimalWASM, &signer)

	// No trust key yet: refused under the default signed policy.
	if code, body := send("POST", "/api/v1/plugins", "application/octet-stream", pkg); code != 403 || body["code"] != "forbidden" {
		t.Fatalf("untrusted install: %d %v", code, body)
	}
	key, _ := json.Marshal(map[string]string{"name": "author", "publicKey": signer.PublicKey()})
	if code, body := send("POST", "/api/v1/plugin-trust-keys", "application/json", key); code != 201 || body["keyId"] != signer.Key.KeyID() {
		t.Fatalf("add trust key: %d %v", code, body)
	}
	// The empty module fails host compilation at install.
	if code, body := send("POST", "/api/v1/plugins", "application/octet-stream", pkg); code != 422 || body["code"] != "validation_failed" {
		t.Fatalf("invalid module: %d %v", code, body)
	}
	// Use the ABI test reactor for installation and approval through the real host.
	wasmPath := filepath.Join(t.TempDir(), "guest.wasm")
	cmd := exec.CommandContext(t.Context(), filepath.Join(runtime.GOROOT(), "bin", "go"),
		"build", "-buildmode=c-shared", "-o", wasmPath, "./testdata/guest")
	cmd.Dir = "../platform/plugins"
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0", "GOWORK=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build ABI test reactor: %v\n%s", err, output)
	}
	wasm, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatal(err)
	}
	pkg = plugintest.Package(t, manifest, wasm, &signer)
	code, body := send("POST", "/api/v1/plugins", "application/octet-stream", pkg)
	if code != 201 || body["held"] != true {
		t.Fatalf("install: %d %v", code, body)
	}
	plugin := body["plugin"].(map[string]any)
	id := plugin["id"].(string)
	if plugin["approved"] != false || plugin["signed"] != true || plugin["pending"] == nil {
		t.Fatalf("held version: %v", plugin)
	}
	if code, body := send("POST", "/api/v1/plugins/"+id+"/enable", "", nil); code != 409 || body["code"] != "conflict" {
		t.Fatalf("enable before approval: %d %v", code, body)
	}
	quotas, _ := plugin["quotaSettings"].([]any)
	if len(quotas) != 1 || quotas[0].(map[string]any)["setting"] != "search_cap" || quotas[0].(map[string]any)["per"] != "day" {
		t.Fatalf("quota settings: %v", plugin["quotaSettings"])
	}
	if code, body := send("POST", "/api/v1/plugins/"+id+"/approve", "application/json", []byte(`{}`)); code != 422 {
		t.Fatalf("approve without the quota setting: %d %v", code, body)
	}
	code, body = send("POST", "/api/v1/plugins/"+id+"/approve", "application/json", []byte(`{"quotaSettings":{"search_cap":40}}`))
	if code != 200 || body["enabled"] != true || body["approved"] != true {
		t.Fatalf("approve: %d %v", code, body)
	}
	if q := body["quotaSettings"].([]any)[0].(map[string]any); q["value"] != float64(40) {
		t.Fatalf("approved quota value: %v", q)
	}
	if code, body := send("GET", "/api/v1/plugins", "", nil); code != 200 || body["policy"] != "signed" || len(body["plugins"].([]any)) != 1 {
		t.Fatalf("list: %d %v", code, body)
	}
	if code, body := send("POST", "/api/v1/plugins/"+id+"/disable", "", nil); code != 200 || body["enabled"] != false {
		t.Fatalf("disable: %d %v", code, body)
	}
	if code, _ := send("DELETE", "/api/v1/plugins/"+id, "", nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code, body := send("GET", "/api/v1/plugins/"+id, "", nil); code != 404 {
		t.Fatalf("get deleted: %d %v", code, body)
	}
}

// Only administrators' event streams carry plugin.changed (PLT-152).
func TestPluginChangedAudience(t *testing.T) {
	if a := httpapi.ChangeAudience(isScanEvent, "plugin.changed", nil); a == nil || a.Permission != "system:manage" {
		t.Fatalf("audience %+v", a)
	}
}
