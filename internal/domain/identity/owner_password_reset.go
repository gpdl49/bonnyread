package identity

import (
	"context"
	"fmt"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/apikey"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/loginchallenge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

type OwnerPasswordResetResult struct {
	Username    string `json:"username"`
	TOTPEnabled bool   `json:"totpEnabled"`
}

// ResetOwnerPassword is the CLI break-glass operation. Callers must have
// database access or a verified break-glass peer on the local endpoint.
func (app *Service) ResetOwnerPassword(ctx context.Context, username, password string) (OwnerPasswordResetResult, error) {
	if err := CheckOfflinePasswordPolicy(password); err != nil {
		return OwnerPasswordResetResult{}, problem(422, "validation_failed", err.Error())
	}
	hash, err := app.passwordHash.newBoundHash(ctx, password)
	if err != nil {
		return OwnerPasswordResetResult{}, err
	}
	var result OwnerPasswordResetResult
	var refused error
	err = app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
		u, err := resettableOwner(ctx, tx.Catalog, username)
		if err != nil {
			refusal, ok := err.(*Problem)
			if !ok || refusal.Status != 403 {
				return err
			}
			refused = refusal
			return recordOwnerResetDenial(log, "ineligible_owner")
		}
		before := u.PrincipalVersion
		if _, err := tx.Catalog.LoginChallenge.Delete().Where(loginchallenge.UserIDEQ(u.ID)).Exec(ctx); err != nil {
			return err
		}
		u, signedOut, err := app.replacePassword(ctx, log, u, hash, "")
		if err != nil {
			return err
		}
		// Carry valid keys to the new version without reviving revoked or stale keys.
		if err := tx.Catalog.APIKey.Update().Where(apikey.UserIDEQ(u.ID), apikey.PrincipalVersionEQ(before), apikey.RevokedAtIsNil()).
			SetPrincipalVersion(u.PrincipalVersion).Exec(ctx); err != nil {
			return err
		}
		// Clear only a live block that follows this username across IP addresses.
		keys := []ThrottleKey{usernameThrottleKey(u.Username)}
		retry, err := ThrottleRetry(ctx, tx.Catalog, keys, app.now().UTC())
		if err != nil {
			return err
		}
		if retry > 0 {
			if err := ThrottleClear(ctx, tx.Catalog, keys); err != nil {
				return err
			}
		}
		totp, err := TotpEnrolled(ctx, tx.Catalog, u.ID)
		if err != nil {
			return err
		}
		result = OwnerPasswordResetResult{Username: u.Username, TOTPEnabled: totp}
		record := UserTarget(u)
		record.Action, record.Outcome, record.System = "auth.password.reset", auditevent.OutcomeOk, "cli"
		record.Diff = map[string]any{"signedOutSessions": signedOut, "clearedUsernameLockout": retry > 0}
		return log.Record(record)
	})
	if err != nil {
		return OwnerPasswordResetResult{}, err
	}
	return result, refused
}

func resettableOwner(ctx context.Context, client *ent.Client, username string) (*ent.User, error) {
	query := client.User.Query().Where(user.KindEQ(user.KindHuman), user.RoleEQ(user.RoleOwner), user.DisabledEQ(false))
	if username != "" {
		owner, err := query.Where(user.UsernameFoldedEQ(FoldUsername(username))).Only(ctx)
		if ent.IsNotFound(err) {
			return nil, problem(403, "forbidden", "The selected account must be an enabled human Owner.")
		}
		return owner, err
	}
	owners, err := query.Order(ent.Asc(user.FieldUsernameFolded)).All(ctx)
	if err != nil {
		return nil, err
	}
	switch len(owners) {
	case 0:
		return nil, problem(403, "forbidden", "There is no enabled human Owner.")
	case 1:
		return owners[0], nil
	default:
		names := make([]string, 0, len(owners))
		for _, owner := range owners {
			names = append(names, fmt.Sprintf("%q", owner.Username))
		}
		return nil, problem(422, "validation_failed", "Use --username to select an Owner: "+strings.Join(names, ", "))
	}
}

func (app *Service) AuditOwnerResetPeerDenied(ctx context.Context) error {
	return app.auditTransact(ctx, func(_ *store.Tx, log *AuditSink) error {
		return recordOwnerResetDenial(log, "local_peer_not_allowed")
	})
}

func recordOwnerResetDenial(log *AuditSink, reason string) error {
	return log.Record(AuditRecord{
		Action: "auth.password.reset", System: "cli", Outcome: auditevent.OutcomeDenied,
		TargetType: "user", Diff: map[string]any{"reason": reason},
	})
}
