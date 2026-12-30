package identity

import (
	"context"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pairingsecret"
)

const (
	BootstrapSecretLifetime = time.Hour
	setupClaimLifetime      = 10 * time.Minute
)

// NewBootstrapSecret stores a fresh bootstrap secret and returns it. Expired
// pairing secrets of either purpose are pruned in the same transaction.
func (app *LocalSignIn) NewBootstrapSecret(ctx context.Context) (string, error) {
	secret, err := RandomToken()
	if err != nil {
		return "", err
	}
	id, err := RandomToken()
	if err != nil {
		return "", err
	}
	err = app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
		exists, err := ownerExists(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		if exists {
			return problem(404, "not_found", "Owner setup is already complete.")
		}
		now := app.now().UTC()
		if _, err := tx.Catalog.PairingSecret.Delete().Where(pairingsecret.ExpiresAtLT(now)).Exec(ctx); err != nil {
			return err
		}
		if err := tx.Catalog.PairingSecret.Create().SetID(TokenHash(id)).SetPurpose(pairingsecret.PurposeBootstrap).
			SetSecretHash(TokenHash(secret)).SetCreatedAt(now).SetExpiresAt(now.Add(BootstrapSecretLifetime)).Exec(ctx); err != nil {
			return err
		}
		return log.Record(AuditRecord{Action: "pairing.created", System: "bootstrap", TargetType: "pairing_secret",
			TargetID: TokenHash(id), Outcome: auditevent.OutcomeOk, Diff: map[string]any{"purpose": "bootstrap"}})
	})
	if err != nil {
		return "", err
	}
	metrics.Secrets.Add(secret)
	return secret, nil
}

// ClaimSetup exchanges an unclaimed bootstrap secret for a setup token (F2
// step 2). The secret stops working immediately; the token is valid for 10
// minutes. Failures count against the IP's sign-in limiter (IAM-058).
func (app *LocalSignIn) ClaimSetup(ctx context.Context, secret string) (string, time.Time, error) {
	ctx, cancel := app.callContext(ctx)
	defer cancel()
	if !app.setupEnabled() {
		return "", time.Time{}, problem(404, "not_found", "Owner setup is configured by the deployment.")
	}
	token, err := RandomToken()
	if err != nil {
		return "", time.Time{}, err
	}
	ip := app.metadata(ctx).IP
	var expires time.Time
	var retry time.Duration
	failed := false
	err = app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
		exists, err := ownerExists(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		if exists {
			return problem(404, "not_found", "Owner setup is already complete.")
		}
		now := app.now().UTC()
		if retry, err = ThrottleRetry(ctx, tx.Catalog, IpThrottleKeys(ip), now); err != nil || retry > 0 {
			return err
		}
		expires = now.Add(setupClaimLifetime)
		claimed, err := tx.Catalog.PairingSecret.Update().Where(
			pairingsecret.SecretHashEQ(TokenHash(strings.TrimSpace(secret))), pairingsecret.PurposeEQ(pairingsecret.PurposeBootstrap),
			pairingsecret.ClaimedAtIsNil(), pairingsecret.ConsumedAtIsNil(), pairingsecret.ExpiresAtGT(now),
		).SetSecretHash(TokenHash(token)).SetClaimedAt(now).SetExpiresAt(expires).Save(ctx)
		if err != nil {
			return err
		}
		if claimed != 1 {
			failed = true
			if err := ThrottleFail(ctx, tx.Catalog, IpThrottleKeys(ip), 1, now); err != nil {
				return err
			}
			return log.Record(AuditRecord{Action: "pairing.claimed", System: "setup_url", TargetType: "pairing_secret",
				Outcome: auditevent.OutcomeDenied, Diff: map[string]any{"method": "setup_url"}})
		}
		return log.Record(AuditRecord{Action: "pairing.claimed", System: "setup_url", TargetType: "pairing_secret",
			Outcome: auditevent.OutcomeOk, Diff: map[string]any{"method": "setup_url"}})
	})
	switch {
	case err != nil:
		return "", time.Time{}, err
	case retry > 0:
		return "", time.Time{}, Throttled(retry)
	case failed:
		return "", time.Time{}, problem(401, "invalid_credentials", "The setup link is invalid or expired.")
	}
	return token, expires, nil
}

// CompleteSetup creates the first Owner from a claimed setup token and signs
// it in (F2 step 2). The token is consumed in the same transaction, so two
// concurrent completions cannot both create an Owner.
func (app *LocalSignIn) CompleteSetup(ctx context.Context, token, username, password string) (LoginSession, error) {
	ctx, cancel := app.callContext(ctx)
	defer cancel()
	if !app.setupEnabled() {
		return LoginSession{}, problem(404, "not_found", "Owner setup is configured by the deployment.")
	}
	exists, err := ownerExists(ctx, app.store.Catalog)
	if err != nil {
		return LoginSession{}, err
	}
	if exists {
		return LoginSession{}, problem(404, "not_found", "Owner setup is already complete.")
	}
	if err := ValidUsername(username); err != nil {
		return LoginSession{}, err
	}
	if err := app.credentials.CheckPasswordPolicy(ctx, password); err != nil {
		return LoginSession{}, err
	}
	phc, err := app.credentials.passwordHash.newBoundHash(ctx, password)
	if err != nil {
		return LoginSession{}, err
	}
	var result LoginSession
	err = app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
		exists, err := ownerExists(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		if exists {
			return problem(404, "not_found", "Owner setup is already complete.")
		}
		now := app.now().UTC()
		consumed, err := tx.Catalog.PairingSecret.Update().Where(
			pairingsecret.SecretHashEQ(TokenHash(token)), pairingsecret.PurposeEQ(pairingsecret.PurposeBootstrap),
			pairingsecret.ClaimedAtNotNil(), pairingsecret.ConsumedAtIsNil(), pairingsecret.ExpiresAtGT(now),
		).SetConsumedAt(now).Save(ctx)
		if err != nil {
			return err
		}
		if consumed != 1 {
			return problem(401, "invalid_credentials", "The setup link expired. Open a new one.")
		}
		// Unused bootstrap secrets die with the first Owner.
		if _, err := tx.Catalog.PairingSecret.Delete().Where(pairingsecret.PurposeEQ(pairingsecret.PurposeBootstrap),
			pairingsecret.ConsumedAtIsNil()).Exec(ctx); err != nil {
			return err
		}
		owner, err := createBootstrapOwner(ctx, tx, log, username, phc)
		if err != nil {
			return err
		}
		if result, err = StartSession(ctx, tx.Catalog, log, owner, "setup_url"); err != nil {
			return err
		}
		if app.credentials.totpRequired(owner) {
			result.Step = LoginStepEnrolTOTP
		}
		return nil
	})
	if err != nil {
		return LoginSession{}, err
	}
	return result, nil
}

// HasOwner reports whether a user exists, which means first-Owner setup is complete.
func (app *LocalSignIn) HasOwner(ctx context.Context) (bool, error) {
	return ownerExists(ctx, app.store.Catalog)
}

// HasLiveBootstrapSecret reports whether rotation is needed at the next tick.
func (app *LocalSignIn) HasLiveBootstrapSecret(ctx context.Context) (bool, error) {
	return app.store.Catalog.PairingSecret.Query().Where(pairingsecret.PurposeEQ(pairingsecret.PurposeBootstrap),
		pairingsecret.ConsumedAtIsNil(), pairingsecret.ExpiresAtGT(app.now().UTC())).Exist(ctx)
}
