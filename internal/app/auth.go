package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	"golang.org/x/crypto/argon2"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/loginchallenge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/session"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

const (
	sessionLifetime   = 12 * time.Hour
	challengeLifetime = 5 * time.Minute
	challengeAttempts = 5
)

// argon2id defaults of IAM-020.
const (
	argonMemory  = 64 * 1024
	argonTime    = 3
	argonThreads = 2
	argonKeyLen  = 32
)

// A pending installation (no Owner yet, set up through the local endpoint or
// the setup URL) has its stable server ID but no legacy password. These sentinel bytes also distinguish it from a sanitised import.
const localBootstrapName = "local-bootstrap"

func pendingLocalServer(server *ent.Server) bool {
	return server.OwnerName == localBootstrapName && len(server.OwnerSalt) == 1 && len(server.OwnerHash) == argonKeyLen
}

// setupOwner creates the first Owner from BOOTSTRAP_OWNER_USERNAME and
// BOOTSTRAP_OWNER_PASSWORD_FILE, or, when neither is set, leaves Owner setup
// to the local endpoint (API-096) and the setup URL (API-100). No other path
// creates the first Owner (IAM-002).
func (app *App) setupOwner(ctx context.Context, name, passwordFile string) error {
	// BOOTSTRAP_OWNER_OIDC_GROUP replaces the setup URL (API-101).
	app.setupURLs.enabled = name == "" && passwordFile == "" && app.oidc.bootstrapGroup == ""
	return app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		server, err := tx.Catalog.Server.Query().Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		hasUsers, err := tx.Catalog.User.Query().Exist(ctx)
		if err != nil {
			return err
		}
		if server != nil {
			app.server = server
			if hasUsers {
				return nil
			}
			if !pendingLocalServer(server) {
				// Upgrade a catalog predating the users table. Its legacy
				// Owner columns are no longer used for sign-in after this.
				phc := encodePHC(server.OwnerSalt, server.OwnerHash, argonMemory, argonTime, argonThreads)
				_, err := createBootstrapOwner(ctx, tx, log, server.OwnerName, phc)
				return err
			}
		}
		if name == "" && passwordFile == "" {
			if server == nil {
				var unusableVerifier [argonKeyLen]byte
				if _, err := rand.Read(unusableVerifier[:]); err != nil {
					return err
				}
				app.server, err = createServer(ctx, tx, localBootstrapName, []byte{0}, unusableVerifier[:])
				return err
			}
			return nil
		}
		if name == "" || passwordFile == "" {
			return errors.New("initial Owner requires BOOTSTRAP_OWNER_USERNAME and BOOTSTRAP_OWNER_PASSWORD_FILE")
		}
		data, err := os.ReadFile(passwordFile)
		if err != nil {
			return errors.New("could not read initial Owner password file")
		}
		password := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
		if len(name) > 128 {
			return errors.New("invalid initial Owner identity")
		}
		if err := checkOfflinePasswordPolicy(password); err != nil {
			return fmt.Errorf("initial Owner: %w", err)
		}
		salt := make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return err
		}
		hash := hashPassword(password, salt)
		if server == nil {
			app.server, err = createServer(ctx, tx, name, salt, hash)
			if err != nil {
				return err
			}
		}
		// A catalog can already have users when the server identity is
		// initialized. Preserve its accounts just as the legacy path did.
		if hasUsers {
			return nil
		}
		_, err = createBootstrapOwner(ctx, tx, log, name, encodePHC(salt, hash, argonMemory, argonTime, argonThreads))
		return err
	})
}

func createServer(ctx context.Context, tx *store.Tx, name string, salt, hash []byte) (*ent.Server, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	return tx.Catalog.Server.Create().SetInstanceID(id.String()).SetOwnerName(name).
		SetOwnerSalt(salt).SetOwnerHash(hash).Save(ctx)
}

func createBootstrapOwner(ctx context.Context, tx *store.Tx, log *identity.AuditSink, name, phc string) (*ent.User, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	owner, err := tx.Catalog.User.Create().SetID(id.String()).SetKind(user.KindHuman).
		SetUsername(name).SetUsernameFolded(foldUsername(name)).SetRole(user.RoleOwner).SetPasswordHash(phc).Save(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := createAssignment(ctx, log, owner, defaultAssignment(user.RoleOwner), "", false); err != nil {
		return nil, err
	}
	record := userTarget(owner)
	record.Action, record.Outcome, record.System = "user.created", auditevent.OutcomeOk, "bootstrap"
	record.Diff = map[string]any{"after": map[string]any{"kind": "human", "role": "owner"}}
	return owner, log.Record(record)
}

func hashPassword(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
}

func encodePHC(salt, key []byte, memory uint32, iterations uint32, threads uint8) string {
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, memory, iterations, threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
}

// hashSlots bounds concurrent argon2id work to GOMAXPROCS (IAM-021).
var hashSlots = make(chan struct{}, runtime.GOMAXPROCS(0))

func newPasswordHash(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	return encodePHC(salt, hashPassword(password, salt), argonMemory, argonTime, argonThreads), nil
}

// verifyPassword checks password against an argon2id PHC string. rehash
// reports stored parameters weaker than the defaults (IAM-020).
func verifyPassword(ctx context.Context, phc, password string) (ok, rehash bool, err error) {
	var version int
	var memory, iterations uint32
	var threads uint8
	parts := strings.Split(phc, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, false, errors.New("unsupported password hash")
	}
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, false, errors.New("unsupported argon2 version")
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &threads); err != nil || threads == 0 || iterations == 0 {
		return false, false, errors.New("invalid argon2 parameters")
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, false, err
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(key) == 0 {
		return false, false, errors.New("invalid argon2 key")
	}
	select {
	case hashSlots <- struct{}{}:
		defer func() { <-hashSlots }()
	case <-ctx.Done():
		return false, false, ctx.Err()
	}
	actual := argon2.IDKey([]byte(password), salt, iterations, memory, threads, uint32(len(key)))
	ok = subtle.ConstantTimeCompare(actual, key) == 1
	return ok, memory < argonMemory || iterations < argonTime || threads < argonThreads, nil
}

// dummyHash is verified for unknown users so their timing matches a wrong
// password (IAM-059).
var dummyHash = sync.OnceValue(func() string {
	phc, err := newPasswordHash(rand.Text())
	if err != nil {
		panic(err)
	}
	return phc
})

func tokenHash(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}

func randomToken() (string, error) {
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(random), nil
}

// Login verifies a password (F1). A user with TOTP gets a challenge; a user
// who must enrol TOTP (IAM-024) gets a session limited to enrolment.
//
// The limiter (IAM-058) is checked first for the IP, the username and the
// pair; the keys do not depend on whether the user exists. An unknown user
// is verified against a dummy hash and fails through the same transaction as
// a wrong password, so responses and timing match (IAM-059).
func (app *App) Login(ctx context.Context, name, password string) (httpapi.LoginSession, error) {
	keys := throttleKeys(httpapi.RequestMetaFrom(ctx).IP, name)
	retry, err := throttleRetry(ctx, app.store.Catalog, keys, app.now().UTC())
	if err != nil {
		return httpapi.LoginSession{}, err
	}
	if retry > 0 {
		return httpapi.LoginSession{}, throttled(retry)
	}
	candidate, err := app.store.Catalog.User.Query().
		Where(user.UsernameFoldedEQ(foldUsername(name)), user.KindEQ(user.KindHuman)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return httpapi.LoginSession{}, err
	}
	phc := dummyHash()
	if candidate != nil && candidate.PasswordHash != "" {
		phc = candidate.PasswordHash
	}
	ok, rehash, err := verifyPassword(ctx, phc, password)
	if err != nil {
		return httpapi.LoginSession{}, err
	}
	if candidate == nil || candidate.PasswordHash == "" || candidate.Disabled || !ok {
		weight := 1
		if candidate == nil && suspiciousNames[foldUsername(name)] {
			weight = suspiciousNameWeight
		}
		return httpapi.LoginSession{}, app.loginDenied(ctx, candidate, "password", keys, weight)
	}
	var result httpapi.LoginSession
	err = app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		u, err := tx.Catalog.User.Get(ctx, candidate.ID)
		if err != nil {
			return err
		}
		if rehash {
			replacement, err := newPasswordHash(password)
			if err != nil {
				return err
			}
			if u, err = tx.Catalog.User.UpdateOne(u).SetPasswordHash(replacement).Save(ctx); err != nil {
				return err
			}
		}
		enrolled, err := totpEnrolled(ctx, tx.Catalog, u.ID)
		if err != nil {
			return err
		}
		if enrolled {
			challenge, err := randomToken()
			if err != nil {
				return err
			}
			result = httpapi.LoginSession{Step: httpapi.LoginStepTOTP, Challenge: challenge}
			return tx.Catalog.LoginChallenge.Create().SetID(tokenHash(challenge)).SetUserID(u.ID).
				SetPrincipalVersion(u.PrincipalVersion).SetExpiresAt(app.now().UTC().Add(challengeLifetime)).Exec(ctx)
		}
		if result, err = startSession(ctx, tx.Catalog, log, u, "password"); err != nil {
			return err
		}
		if err := throttleClear(ctx, tx.Catalog, keys); err != nil {
			return err
		}
		if app.totpRequired(u) {
			result.Step = httpapi.LoginStepEnrolTOTP
		}
		return nil
	})
	return result, err
}

// startSession creates a session for u and records `auth.login`.
func startSession(ctx context.Context, client *ent.Client, log *identity.AuditSink, u *ent.User, method string) (httpapi.LoginSession, error) {
	return startIdentitySession(ctx, client, log, u, "", map[string]any{"method": method})
}

// startIdentitySession creates a session for u issued by the identity
// identityID, when not empty, so losing that identity revokes it (IAM-042),
// and records `auth.login` with diff.
func startIdentitySession(ctx context.Context, client *ent.Client, log *identity.AuditSink, u *ent.User, identityID string, diff map[string]any) (httpapi.LoginSession, error) {
	token, err := randomToken()
	if err != nil {
		return httpapi.LoginSession{}, err
	}
	now := time.Now().UTC()
	expires := now.Add(sessionLifetime)
	id := tokenHash(token)
	create := client.Session.Create().SetID(id).SetUserID(u.ID).SetPrincipalVersion(u.PrincipalVersion).
		SetCreatedAt(now).SetExpiresAt(expires)
	if identityID != "" {
		create.SetIdentityID(identityID)
	}
	if err := create.Exec(ctx); err != nil {
		return httpapi.LoginSession{}, err
	}
	if err := client.User.UpdateOne(u).SetLastLoginAt(now).Exec(ctx); err != nil {
		return httpapi.LoginSession{}, err
	}
	record := userTarget(u)
	record.Action, record.Outcome, record.Diff = "auth.login", auditevent.OutcomeOk, diff
	record.ActorUser, record.ActorCredential, record.ActorCredentialKind = u, id, auditevent.ActorCredentialKindSession
	if err := log.Record(record); err != nil {
		return httpapi.LoginSession{}, err
	}
	return httpapi.LoginSession{Token: token, ExpiresAt: expires}, nil
}

// loginDenied counts the failure for the throttle keys and records it, then
// returns the generic 401 (F1 step 6). An unknown username is not recorded,
// so a password typed into the username field does not reach the audit log.
func (app *App) loginDenied(ctx context.Context, u *ent.User, method string, keys []throttleKey, weight int) error {
	err := app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		if err := throttleFail(ctx, tx.Catalog, keys, weight, app.now().UTC()); err != nil {
			return err
		}
		record := identity.AuditRecord{TargetType: "user"}
		if u != nil {
			record = userTarget(u)
		}
		record.Action, record.Outcome, record.Diff = "auth.login", auditevent.OutcomeDenied, map[string]any{"method": method}
		return log.Record(record)
	})
	if err != nil {
		return err
	}
	return problem(401, "invalid_credentials", "Invalid username or password")
}

// LoginTOTP completes a challenge with a TOTP code or a recovery code (F1
// step 3). Failed attempts are counted and recorded; the fifth failure ends
// the challenge. The sign-in limiter (IAM-058) covers these checks: an
// unknown challenge counts against the IP, a wrong code against the IP, the
// user and the pair.
func (app *App) LoginTOTP(ctx context.Context, challenge, code, recoveryCode string) (httpapi.LoginSession, error) {
	var result httpapi.LoginSession
	failed := false
	ip := httpapi.RequestMetaFrom(ctx).IP
	var retry time.Duration
	err := app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		now := app.now().UTC()
		var err error
		if retry, err = throttleRetry(ctx, tx.Catalog, ipThrottleKeys(ip), now); err != nil || retry > 0 {
			return err
		}
		pending, err := tx.Catalog.LoginChallenge.Query().
			Where(loginchallenge.IDEQ(tokenHash(challenge)), loginchallenge.ExpiresAtGT(now)).Only(ctx)
		if ent.IsNotFound(err) {
			failed = true
			return throttleFail(ctx, tx.Catalog, ipThrottleKeys(ip), 1, now)
		}
		if err != nil {
			return err
		}
		u, err := tx.Catalog.User.Get(ctx, pending.UserID)
		if err != nil {
			return err
		}
		keys := throttleKeys(ip, u.Username)
		if retry, err = throttleRetry(ctx, tx.Catalog, keys, now); err != nil || retry > 0 {
			return err
		}
		if u.Disabled || u.PrincipalVersion != pending.PrincipalVersion {
			failed = true
			return tx.Catalog.LoginChallenge.DeleteOne(pending).Exec(ctx)
		}
		method := "password+totp"
		var ok bool
		if code != "" {
			ok, err = useTOTP(ctx, tx.Catalog, u.ID, code, now)
		} else {
			method = "password+recovery_code"
			ok, err = useRecoveryCode(ctx, tx.Catalog, u.ID, recoveryCode, now)
		}
		if err != nil {
			return err
		}
		if !ok {
			failed = true
			if pending.Attempts+1 >= challengeAttempts {
				err = tx.Catalog.LoginChallenge.DeleteOne(pending).Exec(ctx)
			} else {
				err = tx.Catalog.LoginChallenge.UpdateOne(pending).AddAttempts(1).Exec(ctx)
			}
			if err != nil {
				return err
			}
			if err := throttleFail(ctx, tx.Catalog, keys, 1, now); err != nil {
				return err
			}
			record := userTarget(u)
			record.Action, record.Outcome, record.Diff = "auth.login", auditevent.OutcomeDenied, map[string]any{"method": method}
			return log.Record(record)
		}
		if err := tx.Catalog.LoginChallenge.DeleteOne(pending).Exec(ctx); err != nil {
			return err
		}
		if recoveryCode != "" {
			used := userTarget(u)
			used.Action, used.Outcome, used.Diff = "auth.recovery_code.used", auditevent.OutcomeOk, map[string]any{"purpose": "sign_in"}
			used.ActorUser = u
			if err := log.Record(used); err != nil {
				return err
			}
		}
		if result, err = startSession(ctx, tx.Catalog, log, u, method); err != nil {
			return err
		}
		return throttleClear(ctx, tx.Catalog, keys)
	})
	switch {
	case err == nil && retry > 0:
		return httpapi.LoginSession{}, throttled(retry)
	case err == nil && failed:
		err = problem(401, "invalid_credentials", "Invalid code")
	}
	return result, err
}

// Authenticate resolves a session cookie or an API key to its principal
// (F4 steps 1–3). The credential must carry the user's current
// principal_version (IAM-016).
func (app *App) Authenticate(ctx context.Context, kind access.CredentialKind, secret string) (access.Principal, error) {
	switch kind {
	case access.CredentialSession:
		return app.authenticateSession(ctx, secret)
	case access.CredentialDevice:
		return app.authenticateDevice(ctx, secret)
	case access.CredentialAPIKey:
		return app.authenticateAPIKey(ctx, secret)
	}
	return access.Principal{}, nil
}

func (app *App) authenticateSession(ctx context.Context, token string) (access.Principal, error) {
	if len(token) != 43 {
		return access.Principal{}, nil
	}
	id := tokenHash(token)
	// A role change advances both versions in one transaction. Read them in
	// one statement so a valid session cannot look revoked across that commit.
	const sessionVersionColumn = "session_principal_version"
	u, err := app.store.Catalog.User.Query().Where(func(q *entsql.Selector) {
		sessions := entsql.Table(session.Table)
		q.Join(sessions).On(q.C(user.FieldID), sessions.C(session.FieldUserID))
		q.Where(entsql.EQ(sessions.C(session.FieldID), id))
		q.Where(entsql.GT(sessions.C(session.FieldExpiresAt), time.Now().UTC()))
		q.AppendSelectAs(sessions.C(session.FieldPrincipalVersion), sessionVersionColumn)
	}).Only(ctx)
	if ent.IsNotFound(err) || (err == nil && u.Disabled) {
		return access.Principal{}, nil
	}
	if err != nil {
		return access.Principal{}, err
	}
	value, err := u.Value(sessionVersionColumn)
	if err != nil {
		return access.Principal{}, err
	}
	version, ok := value.(int64)
	if !ok {
		return access.Principal{}, fmt.Errorf("unexpected session principal version type %T", value)
	}
	if version != u.PrincipalVersion {
		return access.Principal{}, problem(401, "credential_revoked", "The account changed; sign in again.")
	}
	principal, err := app.principalFor(ctx, u, access.CredentialSession, id)
	if err != nil {
		return access.Principal{}, err
	}
	if app.totpRequired(u) {
		enrolled, err := totpEnrolled(ctx, app.store.Catalog, u.ID)
		if err != nil {
			return access.Principal{}, err
		}
		principal.TOTPEnrolmentRequired = !enrolled
	}
	return principal, nil
}

// Logout deletes the session row for one cookie, so a replayed cookie no
// longer authenticates. Other sessions are untouched.
func (app *App) Logout(ctx context.Context, token string) error {
	if len(token) != 43 {
		return nil
	}
	return app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		id := tokenHash(token)
		row, err := tx.Catalog.Session.Get(ctx, id)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := tx.Catalog.Session.DeleteOne(row).Exec(ctx); err != nil {
			return err
		}
		if row.UserID == "" {
			return nil
		}
		u, err := tx.Catalog.User.Get(ctx, row.UserID)
		if err != nil {
			return err
		}
		record := userTarget(u)
		record.Action, record.Outcome = "auth.logout", auditevent.OutcomeOk
		record.ActorUser, record.ActorCredential, record.ActorCredentialKind = u, id, auditevent.ActorCredentialKindSession
		return log.Record(record)
	})
}
