package app

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/sdk/trace"

	"github.com/gpdl49/bonnyread/internal/platform/logging"
	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
)

func TestSetupOperatorOutputIsOnlyPlainLine(t *testing.T) {
	var stdout bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(logging.New(&stdout, false, "fixture-node", &slog.HandlerOptions{Level: slog.LevelDebug}))
	t.Cleanup(func() { slog.SetDefault(previous) })
	provider := trace.NewTracerProvider()
	t.Cleanup(func() { _ = provider.Shutdown(t.Context()) })
	t.Cleanup(telemetry.UseProvider(provider))

	h := openIdentityApp(t, func(c *Config) {
		c.OwnerName, c.OwnerPasswordFile, c.SetupURLLog = "", "", true
	})
	h.core.setupURLs.out = &stdout
	if err := h.core.startSetupURL(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.core.stopSetupURL)

	const prefix = identityOrigin + "/setup#t="
	var secret string
	for line := range strings.SplitSeq(stdout.String(), "\n") {
		if strings.HasPrefix(line, prefix) {
			if secret != "" {
				t.Fatal("duplicate setup operator line")
			}
			secret = strings.TrimPrefix(line, prefix)
		}
	}
	if len(secret) != 43 {
		t.Fatal("missing setup operator line")
	}

	h.expect(h.send("POST", "/api/v1/setup/claim?token="+secret, setupClaimBody(secret), credential{}), http.StatusBadRequest, "query_credential_rejected")
	claim := h.send("POST", "/api/v1/setup/claim", setupClaimBody(secret), credential{})
	h.expect(claim, http.StatusNoContent, "")
	h.expect(h.send("POST", "/api/v1/setup/claim", setupClaimBody(secret), credential{}), http.StatusUnauthorized, "invalid_credentials")
	completed := h.send("POST", "/api/v1/setup/complete", loginBody("setup-owner", identityPassword), cookieCredential(setupCookieOf(t, claim)))
	h.expect(completed, http.StatusOK, "")
	var session *http.Cookie
	for _, cookie := range completed.Result().Cookies() {
		if cookie.Name == "__Host-br_session" {
			session = cookie
		}
	}
	if session == nil {
		t.Fatal("setup did not create a session")
	}
	response := h.send("GET", "/api/v1/users", "", cookieCredential(session))
	h.expect(response, http.StatusOK, "")
	requestID := response.Header().Get("X-Request-Id")
	owner, err := h.core.store.Catalog.User.Query().Only(t.Context())
	if err != nil {
		t.Fatal("could not load fixture Owner")
	}
	h.core.stopSetupURL()

	// Prove the bare value is registered even after the original setup line.
	slog.Info("fixture error", "error", "a bootstrap failure with "+secret)
	var plain, records int
	var correlated bool
	for line := range strings.SplitSeq(strings.TrimSpace(stdout.String()), "\n") {
		if strings.HasPrefix(line, prefix) {
			plain++
			continue
		}
		records++
		if strings.Contains(line, secret) {
			t.Fatal("bootstrap secret in a server log record")
		}
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["node"] != "fixture-node" {
			t.Fatal("stdout contains a non-JSON log or a missing node")
		}
		if entry["request_id"] == requestID && entry["user_id"] == owner.ID {
			traceID, _ := entry["trace_id"].(string)
			spanID, _ := entry["span_id"].(string)
			correlated = len(traceID) == 32 && len(spanID) == 16
		}
	}
	if plain != 1 || records == 0 || !correlated {
		t.Fatalf("got %d operator lines, %d log lines, HTTP correlation %t", plain, records, correlated)
	}
}

func TestSetupOperatorWriterHasOneCaller(t *testing.T) {
	fset := token.NewFileSet()
	packages, err := parser.ParseDir(fset, ".", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	const writer = "writeSetupURLOperatorOutput"
	var references int
	for _, pkg := range packages {
		for _, file := range pkg.Files {
			ast.Inspect(file, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.FuncDecl:
					if node.Name.Name == writer {
						return false
					}
				case *ast.Ident:
					if node.Name == writer {
						references++
					}
				}
				return true
			})
		}
	}
	if references != 1 {
		t.Fatalf("setup operator writer has %d references, want exactly one", references)
	}
}
