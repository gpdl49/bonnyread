package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pairingsecret"
)

// Headless first-Owner setup (API-100, F2). While no Owner exists and no
// bootstrap owner is configured, a single-use bootstrap pairing secret is
// kept available. With SETUP_URL_LOG its URL is printed as one line to
// standard output; `bonnyread setup-url` (API-094) prints a fresh one.
const (
	bootstrapSecretLifetime = time.Hour
	setupClaimLifetime      = 10 * time.Minute
	bootstrapCheckInterval  = time.Minute
)

// setupState is the setup-URL configuration (Config.SetupURLLog).
type setupState struct {
	enabled bool      // no bootstrap owner is configured
	log     bool      // print the URL to out
	out     io.Writer // standard output; tests replace it
	stop    context.CancelFunc
	done    chan struct{}
}

func (app *App) setupURL(secret string) string {
	return app.localHTTPURL + "/setup#t=" + secret
}

// ownerExists reports whether first-Owner setup is complete. Every user path
// (bootstrap, local pairing, setup URL) creates an Owner first, so any user
// means setup is done.
func ownerExists(ctx context.Context, client *ent.Client) (bool, error) {
	return client.User.Query().Exist(ctx)
}

// newBootstrapSecret stores a fresh bootstrap secret and returns it. Expired
// pairing secrets of either purpose are pruned in the same transaction.
func (app *App) newBootstrapSecret(ctx context.Context) (string, error) {
	secret, err := identity.RandomToken()
	if err != nil {
		return "", err
	}
	id, err := identity.RandomToken()
	if err != nil {
		return "", err
	}
	err = app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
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
		if err := tx.Catalog.PairingSecret.Create().SetID(identity.TokenHash(id)).SetPurpose(pairingsecret.PurposeBootstrap).
			SetSecretHash(identity.TokenHash(secret)).SetCreatedAt(now).SetExpiresAt(now.Add(bootstrapSecretLifetime)).Exec(ctx); err != nil {
			return err
		}
		return log.Record(identity.AuditRecord{Action: "pairing.created", System: "bootstrap", TargetType: "pairing_secret",
			TargetID: identity.TokenHash(id), Outcome: auditevent.OutcomeOk, Diff: map[string]any{"purpose": "bootstrap"}})
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}

// SetupURL creates a fresh bootstrap secret and returns its setup URL, for
// `bonnyread setup-url` over the local endpoint (API-094). It returns 404 once
// an Owner exists or when a bootstrap owner is configured.
func (app *App) SetupURL(ctx context.Context) (string, error) {
	if !app.setupURLs.enabled {
		return "", problem(404, "not_found", "Owner setup is configured by the deployment.")
	}
	secret, err := app.newBootstrapSecret(ctx)
	if err != nil {
		return "", err
	}
	return app.setupURL(secret), nil
}

// printSetupURL creates a secret and prints its URL when SETUP_URL_LOG is set.
func (app *App) printSetupURL(ctx context.Context) error {
	secret, err := app.newBootstrapSecret(ctx)
	if err != nil {
		return err
	}
	if app.setupURLs.log {
		// Losing the printed URL must not stop the core: `bonnyread
		// setup-url` creates another (a Windows service has no stdout).
		if _, err := fmt.Fprintln(app.setupURLs.out, app.setupURL(secret)); err != nil {
			slog.WarnContext(ctx, "No Owner exists, and the setup URL could not be printed; run `bonnyread setup-url` on the server", "error", err)
			return nil
		}
		slog.InfoContext(ctx, "No Owner exists; open the setup URL printed above to create one", "expires_in", bootstrapSecretLifetime.String())
	} else {
		slog.InfoContext(ctx, "No Owner exists; run `bonnyread setup-url` on the server to create one")
	}
	return nil
}

// startSetupURL keeps a bootstrap secret available while no Owner exists. A
// restart cannot recover an earlier secret, so one is created at start; later
// ones replace expired secrets.
func (app *App) startSetupURL(ctx context.Context) error {
	if !app.setupURLs.enabled {
		return nil
	}
	exists, err := ownerExists(ctx, app.store.Catalog)
	if err != nil || exists {
		return err
	}
	if err := app.printSetupURL(ctx); err != nil {
		return err
	}
	ctx, app.setupURLs.stop = context.WithCancel(context.WithoutCancel(ctx))
	app.setupURLs.done = make(chan struct{})
	go func() {
		defer close(app.setupURLs.done)
		ticker := time.NewTicker(bootstrapCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			done, err := app.replaceSetupURL(ctx)
			if err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "Could not refresh the Owner setup URL", "error", err)
			}
			if done {
				return
			}
		}
	}()
	return nil
}

func (app *App) stopSetupURL() {
	if app.setupURLs.stop != nil {
		app.setupURLs.stop()
		<-app.setupURLs.done
		app.setupURLs.stop = nil
	}
}

// replaceSetupURL prints a new URL when no live bootstrap secret remains. It
// reports done once an Owner exists.
func (app *App) replaceSetupURL(ctx context.Context) (bool, error) {
	exists, err := ownerExists(ctx, app.store.Catalog)
	if err != nil || exists {
		return exists, err
	}
	live, err := app.store.Catalog.PairingSecret.Query().Where(pairingsecret.PurposeEQ(pairingsecret.PurposeBootstrap),
		pairingsecret.ConsumedAtIsNil(), pairingsecret.ExpiresAtGT(app.now().UTC())).Exist(ctx)
	if err != nil || live {
		return false, err
	}
	return false, app.printSetupURL(ctx)
}

// ClaimSetup exchanges an unclaimed bootstrap secret for a setup token (F2
// step 2). The secret stops working immediately; the token is valid for 10
// minutes. Failures count against the IP's sign-in limiter (IAM-058).
func (app *App) ClaimSetup(ctx context.Context, secret string) (string, time.Time, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	if !app.setupURLs.enabled {
		return "", time.Time{}, problem(404, "not_found", "Owner setup is configured by the deployment.")
	}
	token, err := identity.RandomToken()
	if err != nil {
		return "", time.Time{}, err
	}
	ip := httpapi.RequestMetaFrom(ctx).IP
	var expires time.Time
	var retry time.Duration
	failed := false
	err = app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		exists, err := ownerExists(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		if exists {
			return problem(404, "not_found", "Owner setup is already complete.")
		}
		now := app.now().UTC()
		if retry, err = identity.ThrottleRetry(ctx, tx.Catalog, identity.IpThrottleKeys(ip), now); err != nil || retry > 0 {
			return err
		}
		expires = now.Add(setupClaimLifetime)
		claimed, err := tx.Catalog.PairingSecret.Update().Where(
			pairingsecret.SecretHashEQ(identity.TokenHash(strings.TrimSpace(secret))), pairingsecret.PurposeEQ(pairingsecret.PurposeBootstrap),
			pairingsecret.ClaimedAtIsNil(), pairingsecret.ConsumedAtIsNil(), pairingsecret.ExpiresAtGT(now),
		).SetSecretHash(identity.TokenHash(token)).SetClaimedAt(now).SetExpiresAt(expires).Save(ctx)
		if err != nil {
			return err
		}
		if claimed != 1 {
			failed = true
			if err := identity.ThrottleFail(ctx, tx.Catalog, identity.IpThrottleKeys(ip), 1, now); err != nil {
				return err
			}
			return log.Record(identity.AuditRecord{Action: "pairing.claimed", System: "setup_url", TargetType: "pairing_secret",
				Outcome: auditevent.OutcomeDenied, Diff: map[string]any{"method": "setup_url"}})
		}
		return log.Record(identity.AuditRecord{Action: "pairing.claimed", System: "setup_url", TargetType: "pairing_secret",
			Outcome: auditevent.OutcomeOk, Diff: map[string]any{"method": "setup_url"}})
	})
	switch {
	case err != nil:
		return "", time.Time{}, err
	case retry > 0:
		return "", time.Time{}, httpapi.Throttled(retry)
	case failed:
		return "", time.Time{}, problem(401, "invalid_credentials", "The setup link is invalid or expired.")
	}
	return token, expires, nil
}

// CompleteSetup creates the first Owner from a claimed setup token and signs
// it in (F2 step 2). The token is consumed in the same transaction, so two
// concurrent completions cannot both create an Owner.
func (app *App) CompleteSetup(ctx context.Context, token, username, password string) (identity.LoginSession, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	if !app.setupURLs.enabled {
		return identity.LoginSession{}, problem(404, "not_found", "Owner setup is configured by the deployment.")
	}
	exists, err := ownerExists(ctx, app.store.Catalog)
	if err != nil {
		return identity.LoginSession{}, err
	}
	if exists {
		return identity.LoginSession{}, problem(404, "not_found", "Owner setup is already complete.")
	}
	if err := identity.ValidUsername(username); err != nil {
		return identity.LoginSession{}, err
	}
	if err := app.credentials.CheckPasswordPolicy(ctx, password); err != nil {
		return identity.LoginSession{}, httpapi.IdentityProblem(err)
	}
	phc, err := identity.NewBoundPasswordHash(ctx, password)
	if err != nil {
		return identity.LoginSession{}, err
	}
	var result identity.LoginSession
	err = app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		exists, err := ownerExists(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		if exists {
			return problem(404, "not_found", "Owner setup is already complete.")
		}
		now := app.now().UTC()
		consumed, err := tx.Catalog.PairingSecret.Update().Where(
			pairingsecret.SecretHashEQ(identity.TokenHash(token)), pairingsecret.PurposeEQ(pairingsecret.PurposeBootstrap),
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
		if result, err = identity.StartSession(ctx, tx.Catalog, log, owner, "setup_url"); err != nil {
			return err
		}
		if app.totpRequired(owner) {
			result.Step = identity.LoginStepEnrolTOTP
		}
		return nil
	})
	if err != nil {
		return identity.LoginSession{}, err
	}
	return result, nil
}
