//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/localpeer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

func TestResetPasswordRunningSQLite(t *testing.T) {
	base := t.TempDir()
	ownerFile := filepath.Join(base, "password")
	if err := os.WriteFile(ownerFile, []byte(resetTestOldPassword), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"library", "downloads"} {
		if err := os.Mkdir(filepath.Join(base, name), 0750); err != nil {
			t.Fatal(err)
		}
	}
	state := filepath.Join(base, "state")
	t.Setenv("BONNYREAD_STATE_DIR", state)
	t.Setenv("BONNYREAD_DB_DSN", "")
	cfg := app.Config{
		StateDir: state, OwnerName: "owner", OwnerPasswordFile: ownerFile,
		LibraryDir: filepath.Join(base, "library"), DownloadDir: filepath.Join(base, "downloads"),
		IndexerOrigin: "http://127.0.0.1:1", IndexerKey: "fixture-key",
		NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader-key",
		PasswordHash: identity.PasswordHashConfig{MemoryKiB: 19456, Iterations: 2, Parallelism: 1},
	}
	core, err := app.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = core.Close()
		}
	})
	if err := core.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closed {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := core.Stop(ctx); err != nil {
			t.Error(err)
		}
	})

	local := httpapi.NewLocalPairingHandler(core)
	socket := serveResetTestEndpoint(t, local)
	t.Setenv("BONNYREAD_LOCAL_ENDPOINT", socket)
	prior, err := core.Login(t.Context(), cfg.OwnerName, resetTestOldPassword)
	if err != nil || prior.Token == "" {
		t.Fatal("could not establish the Owner session")
	}

	public, err := newAPI(core, "http://127.0.0.1:7979")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		serve  http.Handler
		status int
	}{
		{"missing kernel identity", local, http.StatusForbidden},
		{"public API", public, http.StatusNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, httpapi.LocalOwnerResetPath, http.NoBody)
			req.Header.Set("Origin", "http://127.0.0.1:7979")
			test.serve.ServeHTTP(w, req)
			if w.Code != test.status {
				t.Fatalf("reset request returned %d, want %d", w.Code, test.status)
			}
			if test.status == http.StatusForbidden && !strings.Contains(w.Body.String(), "local_peer_not_allowed") {
				t.Fatal("reset was not refused by the peer check")
			}
		})
	}
	if p, err := core.Authenticate(t.Context(), access.CredentialSession, prior.Token); err != nil || !p.Authenticated() {
		t.Fatal("a denied reset ended the Owner session")
	}

	var out, prompts bytes.Buffer
	err = runResetPassword(t.Context(), []string{"--password-file", "-"}, strings.NewReader(resetTestNewPassword), &out, &prompts)
	if err != nil || !strings.Contains(out.String(), `Owner "owner"`) {
		t.Fatalf("local command did not complete: %v", err)
	}
	if p, _ := core.Authenticate(t.Context(), access.CredentialSession, prior.Token); p.Authenticated() {
		t.Fatal("the running server accepted an old session")
	}
	if _, err := core.Login(t.Context(), cfg.OwnerName, resetTestOldPassword); err == nil {
		t.Fatal("the running server accepted the old password")
	}
	if login, err := core.Login(t.Context(), cfg.OwnerName, resetTestNewPassword); err != nil || login.Token == "" {
		t.Fatal("the running server did not accept the new password")
	}
	assertResetPasswordPrivate(t, out.String(), prompts.String())

	// Close the core before inspecting the catalog through a separate connection.
	if err := core.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	err = core.Close()
	closed = true
	if err != nil {
		t.Fatal(err)
	}
	db := openResetTestDB(t, state, "")
	if n, err := db.Catalog.AuditEvent.Query().Where(auditevent.ActionEQ("auth.password.reset"),
		auditevent.OutcomeEQ(auditevent.OutcomeDenied)).Count(t.Context()); err != nil || n != 1 {
		t.Fatal("missing audit record for the refused peer")
	}
}

func serveResetTestEndpoint(t *testing.T, handler http.Handler) string {
	t.Helper()
	parent := ""
	if runtime.GOOS == "linux" {
		parent = "/dev/shm"
	}
	dir, err := os.MkdirTemp(parent, "br-reset-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	group, err := user.LookupGroupId(strconv.Itoa(os.Getegid()))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "run", "reset.sock")
	endpoint, err := localpeer.Listen(path, group.Name, nil, handler)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- endpoint.Serve() }()
	t.Cleanup(func() {
		if err := endpoint.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return path
}
