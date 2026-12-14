package app

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/store/ent/session"
	"github.com/gpdl49/bonnyread/internal/store/ent/totprecoverycode"
	"github.com/gpdl49/bonnyread/internal/store/ent/totpsecret"
	"github.com/gpdl49/bonnyread/internal/store/ent/user"
)

// TOTP parameters of IAM-023 (RFC 6238 defaults).
const (
	totpPeriod        = 30
	totpDigits        = 6
	totpSkew          = 1 // steps accepted either side of the current one
	totpSecretBytes   = 20
	recoveryCodeCount = 10
	totpIssuer        = "Bonnyread"
)

var base32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

// hotp is RFC 4226 HOTP with HMAC-SHA-1 and dynamic truncation; TOTP is
// HOTP over the time step (RFC 6238 §4).
func hotp(secret []byte, counter uint64, digits int) string {
	mac := hmac.New(sha1.New, secret)
	var message [8]byte
	binary.BigEndian.PutUint64(message[:], counter)
	mac.Write(message[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset:offset+4]) & 0x7fffffff
	modulus := uint32(1)
	for range digits {
		modulus *= 10
	}
	return fmt.Sprintf("%0*d", digits, value%modulus)
}

func totpStep(t time.Time) int64 { return t.Unix() / totpPeriod }

// matchTOTP returns the time step within ±totpSkew of now whose code equals
// code, or 0. Every candidate is compared, in constant time.
func matchTOTP(secret []byte, code string, now time.Time) int64 {
	if len(code) != totpDigits {
		return 0
	}
	current := totpStep(now)
	var matched int64
	for step := current - totpSkew; step <= current+totpSkew; step++ {
		if subtle.ConstantTimeCompare([]byte(hotp(secret, uint64(step), totpDigits)), []byte(code)) == 1 {
			matched = step
		}
	}
	return matched
}

func otpauthURI(secret []byte, username string) string {
	label := url.PathEscape(totpIssuer + ":" + username)
	query := url.Values{
		"secret": {base32NoPad.EncodeToString(secret)}, "issuer": {totpIssuer}, "algorithm": {"SHA1"},
		"digits": {fmt.Sprint(totpDigits)}, "period": {fmt.Sprint(totpPeriod)},
	}
	return "otpauth://totp/" + label + "?" + query.Encode()
}

// newRecoveryCode returns an 80-bit code as four groups of four base32
// characters. Codes are stored as SHA-256 hashes; 80 bits keep an offline
// search of the hashes infeasible without a slow hash.
func newRecoveryCode() (string, error) {
	raw := make([]byte, 10)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	text := strings.ToLower(base32NoPad.EncodeToString(raw))
	return text[0:4] + "-" + text[4:8] + "-" + text[8:12] + "-" + text[12:16], nil
}

func normalizeRecoveryCode(code string) string {
	return strings.ToLower(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
}

func recoveryCodeHash(code string) string { return tokenHash(normalizeRecoveryCode(code)) }

// useTOTP verifies a code against the user's confirmed secret and records its
// step, so the same code (or an earlier step's) is refused afterwards
// (IAM-023). The conditional update keeps this safe under concurrency.
func useTOTP(ctx context.Context, client *ent.Client, userID, code string, now time.Time) (bool, error) {
	secret, err := client.TotpSecret.Query().Where(totpsecret.UserIDEQ(userID), totpsecret.ConfirmedAtNotNil()).Only(ctx)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	step := matchTOTP(secret.Secret, code, now)
	if step == 0 || step <= secret.LastUsedStep {
		return false, nil
	}
	updated, err := client.TotpSecret.Update().
		Where(totpsecret.IDEQ(secret.ID), totpsecret.LastUsedStepLT(step)).SetLastUsedStep(step).Save(ctx)
	return updated == 1, err
}

// useRecoveryCode marks one unused recovery code as used (IAM-023).
func useRecoveryCode(ctx context.Context, client *ent.Client, userID, code string, now time.Time) (bool, error) {
	updated, err := client.TotpRecoveryCode.Update().
		Where(totprecoverycode.UserIDEQ(userID), totprecoverycode.CodeHashEQ(recoveryCodeHash(code)), totprecoverycode.UsedAtIsNil()).
		SetUsedAt(now).Save(ctx)
	return updated == 1, err
}

// replaceRecoveryCodes deletes the user's recovery codes and stores ten new
// hashed codes, returning the plain codes once.
func replaceRecoveryCodes(ctx context.Context, client *ent.Client, userID string) ([]string, error) {
	if _, err := client.TotpRecoveryCode.Delete().Where(totprecoverycode.UserIDEQ(userID)).Exec(ctx); err != nil {
		return nil, err
	}
	codes := make([]string, 0, recoveryCodeCount)
	creates := make([]*ent.TotpRecoveryCodeCreate, 0, recoveryCodeCount)
	for range recoveryCodeCount {
		code, err := newRecoveryCode()
		if err != nil {
			return nil, err
		}
		codes = append(codes, code)
		creates = append(creates, client.TotpRecoveryCode.Create().SetUserID(userID).SetCodeHash(recoveryCodeHash(code)))
	}
	return codes, client.TotpRecoveryCode.CreateBulk(creates...).Exec(ctx)
}

func totpEnrolled(ctx context.Context, client *ent.Client, userID string) (bool, error) {
	return client.TotpSecret.Query().Where(totpsecret.UserIDEQ(userID), totpsecret.ConfirmedAtNotNil()).Exist(ctx)
}

// totpRequired applies IAM-024: Owners and Admins need TOTP unless the server
// is loopback-only.
func (app *App) totpRequired(u *ent.User) bool {
	return !app.loopbackOnly && u.Kind == user.KindHuman && (u.Role == user.RoleOwner || u.Role == user.RoleAdmin)
}

// bumpPrincipal increments the user's principal_version (IAM-016) and keeps
// the acting session, if it belongs to the user, on the new version. Other
// sessions and the user's API keys are refused from their next request.
func bumpPrincipal(ctx context.Context, client *ent.Client, u *ent.User) (*ent.User, error) {
	updated, err := client.User.UpdateOne(u).AddPrincipalVersion(1).SetUpdatedAt(time.Now().UTC()).Save(ctx)
	if err != nil {
		return nil, err
	}
	meta := httpapi.RequestMetaFrom(ctx)
	if meta.Principal.CredentialKind == httpapi.CredentialSession && meta.Principal.UserID == u.ID {
		err = client.Session.Update().Where(session.IDEQ(meta.Principal.CredentialID), session.UserIDEQ(u.ID)).
			SetPrincipalVersion(updated.PrincipalVersion).Exec(ctx)
	}
	return updated, err
}

// currentUser loads the request principal's user inside a transaction.
func currentUser(ctx context.Context, client *ent.Client) (*ent.User, error) {
	principal := httpapi.RequestMetaFrom(ctx).Principal
	if !principal.Authenticated() {
		return nil, problem(401, "unauthenticated", "A valid session is required.")
	}
	u, err := client.User.Get(ctx, principal.UserID)
	if ent.IsNotFound(err) {
		return nil, problem(401, "unauthenticated", "A valid session is required.")
	}
	return u, err
}

func userTarget(u *ent.User) auditRecord {
	return auditRecord{targetType: "user", targetID: u.ID, targetName: u.Username}
}

// StartTOTPEnrolment creates or replaces the caller's pending TOTP secret.
func (app *App) StartTOTPEnrolment(ctx context.Context) (gen.TotpEnrolment, error) {
	var enrolment gen.TotpEnrolment
	err := app.transact(ctx, func(tx *store.Tx, _ *auditLog) error {
		u, err := currentUser(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		if u.Kind != user.KindHuman {
			return problem(403, "forbidden", "Service accounts cannot use TOTP.")
		}
		existing, err := tx.Catalog.TotpSecret.Query().Where(totpsecret.UserIDEQ(u.ID)).Only(ctx)
		switch {
		case err == nil && existing.ConfirmedAt != nil:
			return problem(409, "conflict", "Two-step verification is already enabled.")
		case err == nil:
			if err := tx.Catalog.TotpSecret.DeleteOne(existing).Exec(ctx); err != nil {
				return err
			}
		case !ent.IsNotFound(err):
			return err
		}
		secret := make([]byte, totpSecretBytes)
		if _, err := rand.Read(secret); err != nil {
			return err
		}
		if err := tx.Catalog.TotpSecret.Create().SetUserID(u.ID).SetSecret(secret).Exec(ctx); err != nil {
			return err
		}
		enrolment = gen.TotpEnrolment{
			Secret: base32NoPad.EncodeToString(secret), OtpauthUri: otpauthURI(secret, u.Username),
			Algorithm: gen.SHA1, Digits: gen.N6, Period: gen.N30,
		}
		return nil
	})
	return enrolment, err
}

// ConfirmTOTPEnrolment enables the pending secret after a correct code,
// issues ten recovery codes and bumps principal_version, all in one
// transaction with the `auth.totp.enrolled` audit event.
func (app *App) ConfirmTOTPEnrolment(ctx context.Context, code string) ([]string, error) {
	var codes []string
	err := app.transact(ctx, func(tx *store.Tx, log *auditLog) error {
		u, err := currentUser(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		pending, err := tx.Catalog.TotpSecret.Query().Where(totpsecret.UserIDEQ(u.ID)).Only(ctx)
		if ent.IsNotFound(err) {
			return problem(409, "conflict", "Start two-step verification setup first.")
		}
		if err != nil {
			return err
		}
		if pending.ConfirmedAt != nil {
			return problem(409, "conflict", "Two-step verification is already enabled.")
		}
		now := app.now().UTC()
		step := matchTOTP(pending.Secret, code, now)
		if step == 0 {
			return codeRejected()
		}
		if err := tx.Catalog.TotpSecret.UpdateOne(pending).SetConfirmedAt(now).SetLastUsedStep(step).Exec(ctx); err != nil {
			return err
		}
		if codes, err = replaceRecoveryCodes(ctx, tx.Catalog, u.ID); err != nil {
			return err
		}
		if _, err := bumpPrincipal(ctx, tx.Catalog, u); err != nil {
			return err
		}
		record := userTarget(u)
		record.action, record.outcome = "auth.totp.enrolled", auditevent.OutcomeOk
		return log.record(record)
	})
	return codes, err
}

func codeRejected() error {
	return &httpapi.Problem{Status: 422, Code: "validation_failed", Detail: "The code is invalid or was already used."}
}

// DisableTOTP removes TOTP and the recovery codes after a valid code or
// recovery code, unless TOTP is mandatory for the caller (IAM-024).
func (app *App) DisableTOTP(ctx context.Context, code, recoveryCode string) error {
	return app.transact(ctx, func(tx *store.Tx, log *auditLog) error {
		u, err := currentUser(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		enrolled, err := totpEnrolled(ctx, tx.Catalog, u.ID)
		if err != nil {
			return err
		}
		if !enrolled {
			return problem(409, "conflict", "Two-step verification is not enabled.")
		}
		if app.totpRequired(u) {
			return problem(409, "totp_required", "Two-step verification is required for this account on this server.")
		}
		now := app.now().UTC()
		var ok bool
		if code != "" {
			ok, err = useTOTP(ctx, tx.Catalog, u.ID, code, now)
		} else {
			ok, err = useRecoveryCode(ctx, tx.Catalog, u.ID, recoveryCode, now)
		}
		if err != nil {
			return err
		}
		if !ok {
			return codeRejected()
		}
		if _, err := tx.Catalog.TotpSecret.Delete().Where(totpsecret.UserIDEQ(u.ID)).Exec(ctx); err != nil {
			return err
		}
		if _, err := tx.Catalog.TotpRecoveryCode.Delete().Where(totprecoverycode.UserIDEQ(u.ID)).Exec(ctx); err != nil {
			return err
		}
		if _, err := bumpPrincipal(ctx, tx.Catalog, u); err != nil {
			return err
		}
		if recoveryCode != "" {
			used := userTarget(u)
			used.action, used.outcome, used.diff = "auth.recovery_code.used", auditevent.OutcomeOk, map[string]any{"purpose": "totp_disable"}
			if err := log.record(used); err != nil {
				return err
			}
		}
		record := userTarget(u)
		record.action, record.outcome = "auth.totp.disabled", auditevent.OutcomeOk
		return log.record(record)
	})
}

// RegenerateRecoveryCodes replaces the recovery codes after a valid code.
func (app *App) RegenerateRecoveryCodes(ctx context.Context, code string) ([]string, error) {
	var codes []string
	err := app.transact(ctx, func(tx *store.Tx, log *auditLog) error {
		u, err := currentUser(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		ok, err := useTOTP(ctx, tx.Catalog, u.ID, code, app.now().UTC())
		if err != nil {
			return err
		}
		if !ok {
			return codeRejected()
		}
		if codes, err = replaceRecoveryCodes(ctx, tx.Catalog, u.ID); err != nil {
			return err
		}
		record := userTarget(u)
		record.action, record.outcome = "auth.recovery_codes.regenerated", auditevent.OutcomeOk
		return log.record(record)
	})
	return codes, err
}
