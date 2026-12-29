package app

import (
	"context"
	"errors"
	"log/slog"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity/breached"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

const identitySettingsID = "identity"

// errBreachedPassword is the stable IAM-022 rejection for new and changed
// passwords. It never says which list matched.
var errBreachedPassword = problem(422, "password_breached",
	"This password appears in a list of breached passwords. Choose a different one.")

// checkPasswordLength applies the length rule of IAM-022: 12 to 1024 bytes,
// no composition rules.
func checkPasswordLength(password string) error {
	if len(password) < 12 || len(password) > 1024 {
		return problem(422, "validation_failed", "A password has 12 to 1024 bytes.")
	}
	return nil
}

// checkPasswordPolicy applies IAM-022 to a new or changed password: the
// length rule, the bundled breached-password list and, when the Owner turned
// it on, the HIBP range check. An online failure falls back to the bundled
// result and is logged without the password, its hash or the hash prefix.
func (app *App) checkPasswordPolicy(ctx context.Context, password string) error {
	if err := checkPasswordLength(password); err != nil {
		return err
	}
	if breached.Bundled(password) {
		return errBreachedPassword
	}
	online, err := app.breachedOnlineEnabled(ctx)
	if err != nil {
		return err
	}
	if !online {
		return nil
	}
	found, err := app.breachedOnline(ctx, password)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reason := "egress unavailable"
		if errors.Is(err, breached.ErrOnline) {
			reason = err.Error()
		}
		slog.WarnContext(ctx, "Online breached-password check failed; applied the bundled list only", "reason", reason)
		return nil
	}
	if found {
		return errBreachedPassword
	}
	return nil
}

// checkOfflinePasswordPolicy is for passwords read at startup (bootstrap and
// sanitised-import Owner), before settings and egress can be consulted.
func checkOfflinePasswordPolicy(password string) error {
	if len(password) < 12 || len(password) > 1024 {
		return errors.New("the Owner password must have 12 to 1024 bytes")
	}
	if breached.Bundled(password) {
		return errors.New("the Owner password appears in the bundled breached-password list; choose a different one")
	}
	return nil
}

func (app *App) breachedOnline(ctx context.Context, password string) (bool, error) {
	proxy, _, err := settings.Proxy(ctx, app.store.Catalog, nil)
	if err != nil {
		return false, err
	}
	client, err := httpx.New(breached.HIBPPolicy(proxy))
	if err != nil {
		return false, err
	}
	defer client.CloseIdleConnections()
	return breached.HIBP{Client: client, BaseURL: app.breachedOnlineURL}.Breached(ctx, password)
}

func (app *App) breachedOnlineEnabled(ctx context.Context) (bool, error) {
	row, err := app.store.Catalog.IdentitySettings.Get(ctx, identitySettingsID)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return row.BreachedPasswordOnline, nil
}

func identitySettingsBody(row *ent.IdentitySettings) gen.IdentitySettings {
	online, version := false, 1
	if row != nil {
		online, version = row.BreachedPasswordOnline, row.Version
	}
	count := breached.Len()
	return gen.IdentitySettings{BreachedPasswordOnlineCheck: online, BundledBreachedPasswords: &count, Version: &version}
}

func (app *App) GetIdentitySettings(ctx context.Context) (gen.IdentitySettings, error) {
	row, err := app.store.Catalog.IdentitySettings.Get(ctx, identitySettingsID)
	if ent.IsNotFound(err) {
		return identitySettingsBody(nil), nil
	}
	if err != nil {
		return gen.IdentitySettings{}, err
	}
	return identitySettingsBody(row), nil
}

// ReplaceIdentitySettings is Owner-only (IAM-022 online check).
func (app *App) ReplaceIdentitySettings(ctx context.Context, input gen.IdentitySettingsInput) (gen.IdentitySettings, error) {
	var result gen.IdentitySettings
	err := app.userChange(ctx, "settings:manage", func(tx *store.Tx, log *identity.AuditSink, actor *ent.User) error {
		if actor.Role != user.RoleOwner {
			return &deniedError{detail: "Only an Owner may change identity settings."}
		}
		before, err := tx.Catalog.IdentitySettings.Get(ctx, identitySettingsID)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		var row *ent.IdentitySettings
		if before == nil {
			row, err = tx.Catalog.IdentitySettings.Create().SetID(identitySettingsID).
				SetBreachedPasswordOnline(input.BreachedPasswordOnlineCheck).Save(ctx)
		} else {
			row, err = before.Update().SetBreachedPasswordOnline(input.BreachedPasswordOnlineCheck).AddVersion(1).Save(ctx)
		}
		if err != nil {
			return err
		}
		result = identitySettingsBody(row)
		return log.Record(identity.AuditRecord{
			Action: "identity_settings.updated", Outcome: auditevent.OutcomeOk, TargetType: "identity_settings", TargetID: identitySettingsID,
			Diff: map[string]any{
				"before": map[string]any{"breachedPasswordOnlineCheck": before != nil && before.BreachedPasswordOnline},
				"after":  map[string]any{"breachedPasswordOnlineCheck": row.BreachedPasswordOnline},
			},
		})
	})
	return result, err
}
