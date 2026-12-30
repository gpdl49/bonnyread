package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

const (
	resetTestOldPassword = "fixture anterior credential for reset"
	resetTestNewPassword = "fixture replacement credential for reset"
)

func TestResetPasswordSQLite(t *testing.T) {
	testResetPasswordDatabase(t, "")
}

func TestResetPasswordPostgres(t *testing.T) {
	testResetPasswordDatabase(t, storetest.PostgresDSN(t))
}

func testResetPasswordDatabase(t *testing.T, dsn string) {
	t.Helper()
	ctx := t.Context()
	state := t.TempDir()
	t.Setenv("BONNYREAD_STATE_DIR", state)
	t.Setenv("BONNYREAD_DB_DSN", dsn)
	t.Setenv("BONNYREAD_ARGON2_MEMORY_KIB", "19456")
	t.Setenv("BONNYREAD_ARGON2_TIME", "2")
	t.Setenv("BONNYREAD_ARGON2_PARALLELISM", "1")
	db := openResetTestDB(t, state, dsn)
	phc, err := identity.NewPasswordHash(resetTestOldPassword)
	if err != nil {
		t.Fatal(err)
	}
	owner := createResetTestUser(t, db, "OwnerA", user.RoleOwner, false, phc)
	disabled := createResetTestUser(t, db, "Disabled", user.RoleOwner, true, phc)
	viewer := createResetTestUser(t, db, "Viewer", user.RoleViewer, false, phc)
	service := resetTestService(db)
	old, err := service.Login(ctx, owner.Username, resetTestOldPassword)
	if err != nil || old.Token == "" {
		t.Fatal("could not establish the Owner session")
	}
	viewerSession, err := service.Login(ctx, viewer.Username, resetTestOldPassword)
	if err != nil || viewerSession.Token == "" {
		t.Fatal("could not establish the Viewer session")
	}

	now := time.Now().UTC()
	if err := db.Catalog.TotpSecret.Create().SetUserID(owner.ID).
		SetSecret([]byte("synthetic-totp-secret")).SetConfirmedAt(now).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.DeviceCredential.Create().SetID("fixture-device").SetUserID(owner.ID).
		SetName("Fixture device").SetCap([]string{}).SetHint("test").SetSecretHash([]byte("fixture-hash")).
		SetLastUsedAt(now).SetPrincipalVersion(owner.PrincipalVersion).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	keyID, keySecret, err := identity.NewBearerSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.APIKey.Create().SetID(keyID).SetUserID(owner.ID).SetName("Fixture key").
		SetHint("test").SetPermissions([]string{}).SetSecretHash(identity.BearerSecretHash(keySecret)).
		SetPrincipalVersion(owner.PrincipalVersion).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	for range 11 {
		if err := identity.ThrottleFail(ctx, db.Catalog, identity.ThrottleKeys("192.0.2.1", owner.Username), 1, now); err != nil {
			t.Fatal(err)
		}
	}
	// Keep the PostgreSQL connection open to exercise the reset alongside
	// another service instance. Release the writer lock for offline SQLite.
	if dsn == "" {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}

	var logs, out, prompts bytes.Buffer
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prior) })
	runReset := func(password string, args ...string) error {
		return runResetPassword(ctx, append([]string{"--password-file", "-"}, args...),
			strings.NewReader(password), &out, &prompts)
	}
	for _, weak := range []string{"short", "123qweasdzxc"} {
		if err := runReset(weak); err == nil || strings.Contains(err.Error(), weak) {
			t.Fatal("weak password was accepted or exposed")
		}
	}
	if dsn == "" {
		db = openResetTestDB(t, state, dsn)
	}
	unchanged, err := db.Catalog.User.Get(ctx, owner.ID)
	if err != nil || unchanged.PasswordHash != phc || unchanged.PrincipalVersion != owner.PrincipalVersion {
		t.Fatal("weak reset changed the Owner")
	}
	if exists, err := db.Catalog.Session.Get(ctx, identity.TokenHash(old.Token)); err != nil || exists.UserID != owner.ID {
		t.Fatal("weak reset ended the Owner session")
	}
	if n, err := db.Catalog.AuditEvent.Query().Where(auditevent.ActionEQ("auth.password.reset")).Count(ctx); err != nil || n != 0 {
		t.Fatal("weak reset produced an audit change")
	}
	if dsn == "" {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}

	for _, name := range []string{disabled.Username, viewer.Username} {
		if err := runReset(resetTestNewPassword, "--username", name); err == nil || !strings.Contains(err.Error(), "enabled human Owner") {
			t.Fatalf("ineligible user %s was accepted or returned the wrong error", name)
		}
	}
	if err := runReset(resetTestNewPassword + "\r\n"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `Owner "OwnerA"`) || !strings.Contains(out.String(), "Sessions and paired devices were revoked") ||
		!strings.Contains(out.String(), "Two-step verification still applies") {
		t.Fatal("reset confirmation omitted account or credential status")
	}

	if dsn == "" {
		db = openResetTestDB(t, state, dsn)
		service = resetTestService(db)
	}
	after, err := db.Catalog.User.Get(ctx, owner.ID)
	if err != nil || after.PrincipalVersion != owner.PrincipalVersion+1 || !strings.Contains(after.PasswordHash, "m=19456,t=2,p=1") {
		t.Fatal("reset did not use the configured hash and bump the principal version")
	}
	if principal, _ := service.AuthenticateSession(ctx, old.Token); principal.Authenticated() {
		t.Fatal("old Owner session still authenticates")
	}
	if principal, err := service.AuthenticateSession(ctx, viewerSession.Token); err != nil || !principal.Authenticated() {
		t.Fatal("other user's session was revoked")
	}
	if principal, err := service.AuthenticateAPIKey(ctx, identity.ApiKeyPrefix+keyID+"_"+keySecret); err != nil || !principal.Authenticated() {
		t.Fatal("Owner API key was revoked")
	}
	if device, err := db.Catalog.DeviceCredential.Get(ctx, "fixture-device"); err != nil || device.RevokedAt == nil {
		t.Fatal("paired device was not revoked")
	}
	for _, prior := range []*ent.User{disabled, viewer} {
		row, err := db.Catalog.User.Get(ctx, prior.ID)
		if err != nil || row.PasswordHash != phc || row.PrincipalVersion != prior.PrincipalVersion || row.Disabled != prior.Disabled {
			t.Fatal("an ineligible account changed")
		}
	}
	if retry, err := identity.ThrottleRetry(ctx, db.Catalog, identity.ThrottleKeys("192.0.2.1", owner.Username), time.Now().UTC()); err != nil || retry <= 0 {
		t.Fatal("reset cleared IP-specific login throttling")
	}
	if _, err := service.Login(ctx, owner.Username, resetTestOldPassword); err == nil || err.Error() != "invalid_credentials" {
		t.Fatal("old password was accepted or the username-wide lockout remained")
	}
	if login, err := service.Login(ctx, owner.Username, resetTestNewPassword); err != nil || login.Step != identity.LoginStepTOTP || login.Token != "" {
		t.Fatal("new password failed to reach the existing TOTP challenge")
	}

	events, err := db.Catalog.AuditEvent.Query().Where(auditevent.ActionEQ("auth.password.reset")).All(ctx)
	if err != nil || len(events) != 3 {
		t.Fatal("expected one reset and two authorization denials")
	}
	var successes int
	for _, event := range events {
		if event.Outcome == auditevent.OutcomeOk {
			successes++
			if event.TargetID != owner.ID || event.ActorSystem != "cli" || event.Diff["clearedUsernameLockout"] != true {
				t.Fatal("reset audit is missing the target, system actor, or lockout decision")
			}
		}
	}
	if successes != 1 {
		t.Fatal("expected exactly one successful reset audit")
	}
	audit, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	assertResetPasswordPrivate(t, out.String(), prompts.String(), logs.String(), string(audit))
}

func TestResetPasswordRequiresOwnerSelection(t *testing.T) {
	state := t.TempDir()
	t.Setenv("BONNYREAD_STATE_DIR", state)
	t.Setenv("BONNYREAD_DB_DSN", "")
	db := openResetTestDB(t, state, "")
	createResetTestUser(t, db, "Zulu", user.RoleOwner, false, "")
	createResetTestUser(t, db, "Alpha", user.RoleOwner, false, "")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	passwordFile := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(passwordFile, []byte(resetTestNewPassword+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, prompts bytes.Buffer
	args := []string{"--password-file", passwordFile}
	err := runResetPassword(t.Context(), args, strings.NewReader(""), &out, &prompts)
	if err == nil || !strings.Contains(err.Error(), `--username to select an Owner: "Alpha", "Zulu"`) || out.Len() != 0 {
		t.Fatal("ambiguous reset did not list the enabled Owners")
	}
	if err := runResetPassword(t.Context(), append(args, "--username", "zulu"), strings.NewReader(""), &out, &prompts); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `Owner "Zulu"`) {
		t.Fatal("the command did not select the named Owner")
	}
	if err := runResetPassword(t.Context(), []string{resetTestNewPassword}, strings.NewReader(""), &out, &prompts); err == nil ||
		strings.Contains(err.Error(), resetTestNewPassword) {
		t.Fatal("accepted or echoed a password argument")
	}
}

func openResetTestDB(t *testing.T, state, dsn string) *store.Store {
	t.Helper()
	database, err := store.ParseDatabaseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	db, err := store.OpenConfigured(t.Context(), state, database, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func resetTestService(db *store.Store) *identity.Service {
	return identity.NewService(db, identity.NewAuditTransaction(db, httpapi.AuditMetadata), identity.ServiceInputs{
		Metadata: httpapi.AuditMetadata, Now: time.Now, LoopbackOnly: func() bool { return true },
		CloseSessions: func(context.Context, []string) {},
	})
}

func createResetTestUser(t *testing.T, db *store.Store, name string, role user.Role, disabled bool, phc string) *ent.User {
	t.Helper()
	row, err := db.Catalog.User.Create().SetID(uuid.NewString()).SetUsername(name).SetUsernameFolded(identity.FoldUsername(name)).
		SetKind(user.KindHuman).SetRole(role).SetDisabled(disabled).SetPasswordHash(phc).Save(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func assertResetPasswordPrivate(t *testing.T, outputs ...string) {
	t.Helper()
	for _, output := range outputs {
		for _, secret := range []string{resetTestOldPassword, resetTestNewPassword} {
			if strings.Contains(output, secret) || strings.Contains(output, base64.StdEncoding.EncodeToString([]byte(secret))) {
				t.Fatal("password appeared in output, logs, or audit")
			}
		}
	}
}
