package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/totpsecret"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	entsql "entgo.io/ent/dialect/sql"
	"golang.org/x/crypto/argon2"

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
	ArgonMemory  = 64 * 1024
	ArgonTime    = 3
	ArgonThreads = 2
	ArgonKeyLen  = 32
)

func HashPassword(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, ArgonTime, ArgonMemory, ArgonThreads, ArgonKeyLen)
}

func EncodePHC(salt, key []byte, memory uint32, iterations uint32, threads uint8) string {
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, memory, iterations, threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
}

// hashSlots bounds concurrent argon2id work to GOMAXPROCS (IAM-021).
var hashSlots = make(chan struct{}, runtime.GOMAXPROCS(0))

func NewPasswordHash(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	return EncodePHC(salt, HashPassword(password, salt), ArgonMemory, ArgonTime, ArgonThreads), nil
}

// verifyPassword checks password against an argon2id PHC string. rehash
// reports stored parameters weaker than the defaults (IAM-020).
func VerifyPassword(ctx context.Context, phc, password string) (ok, rehash bool, err error) {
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
	return ok, memory < ArgonMemory || iterations < ArgonTime || threads < ArgonThreads, nil
}

// dummyHash is verified for unknown users so their timing matches a wrong
// password (IAM-059).
var DummyHash = sync.OnceValue(func() string {
	phc, err := NewPasswordHash(rand.Text())
	if err != nil {
		panic(err)
	}
	return phc
})

func TokenHash(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}

func RandomToken() (string, error) {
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
func (app *Service) Login(ctx context.Context, name, password string) (LoginSession, error) {
	keys := ThrottleKeys(app.metadata(ctx).IP, name)
	retry, err := ThrottleRetry(ctx, app.store.Catalog, keys, app.now().UTC())
	if err != nil {
		return LoginSession{}, err
	}
	if retry > 0 {
		return LoginSession{}, Throttled(retry)
	}
	candidate, err := app.store.Catalog.User.Query().
		Where(user.UsernameFoldedEQ(FoldUsername(name)), user.KindEQ(user.KindHuman)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return LoginSession{}, err
	}
	phc := DummyHash()
	if candidate != nil && candidate.PasswordHash != "" {
		phc = candidate.PasswordHash
	}
	ok, rehash, err := VerifyPassword(ctx, phc, password)
	if err != nil {
		return LoginSession{}, err
	}
	if candidate == nil || candidate.PasswordHash == "" || candidate.Disabled || !ok {
		weight := 1
		if candidate == nil && SuspiciousNames[FoldUsername(name)] {
			weight = suspiciousNameWeight
		}
		return LoginSession{}, app.LoginDenied(ctx, candidate, "password", keys, weight)
	}
	var result LoginSession
	err = app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
		u, err := tx.Catalog.User.Get(ctx, candidate.ID)
		if err != nil {
			return err
		}
		if rehash {
			replacement, err := NewPasswordHash(password)
			if err != nil {
				return err
			}
			if u, err = tx.Catalog.User.UpdateOne(u).SetPasswordHash(replacement).Save(ctx); err != nil {
				return err
			}
		}
		enrolled, err := TotpEnrolled(ctx, tx.Catalog, u.ID)
		if err != nil {
			return err
		}
		if enrolled {
			challenge, err := RandomToken()
			if err != nil {
				return err
			}
			result = LoginSession{Step: LoginStepTOTP, Challenge: challenge}
			return tx.Catalog.LoginChallenge.Create().SetID(TokenHash(challenge)).SetUserID(u.ID).
				SetPrincipalVersion(u.PrincipalVersion).SetExpiresAt(app.now().UTC().Add(challengeLifetime)).Exec(ctx)
		}
		if result, err = StartSession(ctx, tx.Catalog, log, u, "password"); err != nil {
			return err
		}
		if err := ThrottleClear(ctx, tx.Catalog, keys); err != nil {
			return err
		}
		if app.totpRequired(u) {
			result.Step = LoginStepEnrolTOTP
		}
		return nil
	})
	return result, err
}

// startSession creates a session for u and records `auth.login`.
func StartSession(ctx context.Context, client *ent.Client, log *AuditSink, u *ent.User, method string) (LoginSession, error) {
	return StartIdentitySession(ctx, client, log, u, "", map[string]any{"method": method})
}

// startIdentitySession creates a session for u issued by the identity
// identityID, when not empty, so losing that identity revokes it (IAM-042),
// and records `auth.login` with diff.
func StartIdentitySession(ctx context.Context, client *ent.Client, log *AuditSink, u *ent.User, identityID string, diff map[string]any) (LoginSession, error) {
	token, err := RandomToken()
	if err != nil {
		return LoginSession{}, err
	}
	now := time.Now().UTC()
	expires := now.Add(sessionLifetime)
	id := TokenHash(token)
	create := client.Session.Create().SetID(id).SetUserID(u.ID).SetPrincipalVersion(u.PrincipalVersion).
		SetCreatedAt(now).SetExpiresAt(expires)
	if identityID != "" {
		create.SetIdentityID(identityID)
	}
	if err := create.Exec(ctx); err != nil {
		return LoginSession{}, err
	}
	if err := client.User.UpdateOne(u).SetLastLoginAt(now).Exec(ctx); err != nil {
		return LoginSession{}, err
	}
	record := UserTarget(u)
	record.Action, record.Outcome, record.Diff = "auth.login", auditevent.OutcomeOk, diff
	record.ActorUser, record.ActorCredential, record.ActorCredentialKind = u, id, auditevent.ActorCredentialKindSession
	if err := log.Record(record); err != nil {
		return LoginSession{}, err
	}
	return LoginSession{Token: token, ExpiresAt: expires}, nil
}

// loginDenied counts the failure for the throttle keys and records it, then
// returns the generic 401 (F1 step 6). An unknown username is not recorded,
// so a password typed into the username field does not reach the audit log.
func (app *Service) LoginDenied(ctx context.Context, u *ent.User, method string, keys []ThrottleKey, weight int) error {
	err := app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
		if err := ThrottleFail(ctx, tx.Catalog, keys, weight, app.now().UTC()); err != nil {
			return err
		}
		record := AuditRecord{TargetType: "user"}
		if u != nil {
			record = UserTarget(u)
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
func (app *Service) LoginTOTP(ctx context.Context, challenge, code, recoveryCode string) (LoginSession, error) {
	var result LoginSession
	failed := false
	ip := app.metadata(ctx).IP
	var retry time.Duration
	err := app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
		now := app.now().UTC()
		var err error
		if retry, err = ThrottleRetry(ctx, tx.Catalog, IpThrottleKeys(ip), now); err != nil || retry > 0 {
			return err
		}
		pending, err := tx.Catalog.LoginChallenge.Query().
			Where(loginchallenge.IDEQ(TokenHash(challenge)), loginchallenge.ExpiresAtGT(now)).Only(ctx)
		if ent.IsNotFound(err) {
			failed = true
			return ThrottleFail(ctx, tx.Catalog, IpThrottleKeys(ip), 1, now)
		}
		if err != nil {
			return err
		}
		u, err := tx.Catalog.User.Get(ctx, pending.UserID)
		if err != nil {
			return err
		}
		keys := ThrottleKeys(ip, u.Username)
		if retry, err = ThrottleRetry(ctx, tx.Catalog, keys, now); err != nil || retry > 0 {
			return err
		}
		if u.Disabled || u.PrincipalVersion != pending.PrincipalVersion {
			failed = true
			return tx.Catalog.LoginChallenge.DeleteOne(pending).Exec(ctx)
		}
		method := "password+totp"
		var ok bool
		if code != "" {
			ok, err = app.useTOTP(ctx, tx.Catalog, u.ID, code, now)
		} else {
			method = "password+recovery_code"
			ok, err = app.useRecoveryCode(ctx, tx.Catalog, u.ID, recoveryCode, now)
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
			if err := ThrottleFail(ctx, tx.Catalog, keys, 1, now); err != nil {
				return err
			}
			record := UserTarget(u)
			record.Action, record.Outcome, record.Diff = "auth.login", auditevent.OutcomeDenied, map[string]any{"method": method}
			return log.Record(record)
		}
		if err := tx.Catalog.LoginChallenge.DeleteOne(pending).Exec(ctx); err != nil {
			return err
		}
		if recoveryCode != "" {
			used := UserTarget(u)
			used.Action, used.Outcome, used.Diff = "auth.recovery_code.used", auditevent.OutcomeOk, map[string]any{"purpose": "sign_in"}
			used.ActorUser = u
			if err := log.Record(used); err != nil {
				return err
			}
		}
		if result, err = StartSession(ctx, tx.Catalog, log, u, method); err != nil {
			return err
		}
		return ThrottleClear(ctx, tx.Catalog, keys)
	})
	switch {
	case err == nil && retry > 0:
		return LoginSession{}, Throttled(retry)
	case err == nil && failed:
		err = problem(401, "invalid_credentials", "Invalid code")
	}
	return result, err
}

func (app *Service) AuthenticateSession(ctx context.Context, token string) (access.Principal, error) {
	if len(token) != 43 {
		return access.Principal{}, nil
	}
	id := TokenHash(token)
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
	principal, err := app.PrincipalFor(ctx, u, access.CredentialSession, id)
	if err != nil {
		return access.Principal{}, err
	}
	if app.totpRequired(u) {
		enrolled, err := TotpEnrolled(ctx, app.store.Catalog, u.ID)
		if err != nil {
			return access.Principal{}, err
		}
		principal.TOTPEnrolmentRequired = !enrolled
	}
	return principal, nil
}

// Logout deletes the session row for one cookie, so a replayed cookie no
// longer authenticates. Other sessions are untouched.
func (app *Service) Logout(ctx context.Context, token string) error {
	if len(token) != 43 {
		return nil
	}
	return app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
		id := TokenHash(token)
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
		record := UserTarget(u)
		record.Action, record.Outcome = "auth.logout", auditevent.OutcomeOk
		record.ActorUser, record.ActorCredential, record.ActorCredentialKind = u, id, auditevent.ActorCredentialKindSession
		return log.Record(record)
	})
}

func TotpEnrolled(ctx context.Context, client *ent.Client, userID string) (bool, error) {
	return client.TotpSecret.Query().Where(totpsecret.UserIDEQ(userID), totpsecret.ConfirmedAtNotNil()).Exist(ctx)
}

// currentUser loads the request principal's user inside a transaction.
func (app *Service) CurrentUser(ctx context.Context, client *ent.Client) (*ent.User, error) {
	principal := app.metadata(ctx).Principal
	if !principal.Authenticated() {
		return nil, problem(401, "unauthenticated", "A valid session is required.")
	}
	u, err := client.User.Get(ctx, principal.UserID)
	if ent.IsNotFound(err) {
		return nil, problem(401, "unauthenticated", "A valid session is required.")
	}
	return u, err
}

func UserTarget(u *ent.User) AuditRecord {
	return AuditRecord{TargetType: "user", TargetID: u.ID, TargetName: u.Username}
}

// totpRequired applies IAM-024: Owners and Admins need TOTP unless the server
// is loopback-only.
func (app *Service) totpRequired(u *ent.User) bool {
	return !app.loopbackOnly() && u.Kind == user.KindHuman && (u.Role == user.RoleOwner || u.Role == user.RoleAdmin)
}

// NewBoundPasswordHash uses the shared Argon2 work limit for interactive setup.
func NewBoundPasswordHash(ctx context.Context, password string) (string, error) {
	select {
	case hashSlots <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	phc, err := NewPasswordHash(password)
	<-hashSlots
	return phc, err
}

// OwnerExists reports whether first-Owner setup is complete. Every user path
// (bootstrap, local pairing, setup URL) creates an Owner first, so any user
// means setup is done.
func OwnerExists(ctx context.Context, client *ent.Client) (bool, error) {
	return client.User.Query().Exist(ctx)
}
