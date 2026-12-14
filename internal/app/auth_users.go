package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/store/ent/totprecoverycode"
	"github.com/gpdl49/bonnyread/internal/store/ent/user"
)

// GetPrincipal describes the caller, its effective permissions and its TOTP
// state, including whether IAM-024 applies.
func (app *App) GetPrincipal(ctx context.Context) (gen.Principal, error) {
	principal := httpapi.RequestMetaFrom(ctx).Principal
	u, err := currentUser(ctx, app.store.Catalog)
	if err != nil {
		return gen.Principal{}, err
	}
	summary, err := userSummary(u)
	if err != nil {
		return gen.Principal{}, err
	}
	enrolled, err := totpEnrolled(ctx, app.store.Catalog, u.ID)
	if err != nil {
		return gen.Principal{}, err
	}
	remaining, err := app.store.Catalog.TotpRecoveryCode.Query().
		Where(totprecoverycode.UserIDEQ(u.ID), totprecoverycode.UsedAtIsNil()).Count(ctx)
	if err != nil {
		return gen.Principal{}, err
	}
	permissions := grantsFor(u)
	if principal.Cap != nil {
		permissions = []string{}
		for _, perm := range principal.Cap {
			if httpapi.Allows(principal.Grants, perm) {
				permissions = append(permissions, perm)
			}
		}
	}
	body := gen.Principal{
		User: summary, CredentialKind: gen.PrincipalCredentialKind(principal.CredentialKind),
		Permissions: append([]string{}, permissions...), LoopbackOnly: app.loopbackOnly,
	}
	body.Totp.Enrolled = enrolled
	body.Totp.Required = app.totpRequired(u)
	body.Totp.EnrolmentRequired = body.Totp.Required && !enrolled
	body.Totp.RecoveryCodesRemaining = remaining
	return body, nil
}

var privilegedRoles = map[user.Role]bool{user.RoleOwner: true, user.RoleAdmin: true}

// SetUserRole changes a user's built-in role (IAM-073, IAM-014). The change,
// the principal_version bump (IAM-016) and `role.assigned` commit together.
func (app *App) SetUserRole(ctx context.Context, userID string, role gen.Role) (gen.UserSummary, error) {
	principal := httpapi.RequestMetaFrom(ctx).Principal
	target := user.Role(role)
	if err := user.RoleValidator(target); err != nil {
		return gen.UserSummary{}, problem(422, "validation_failed", "Unknown role.")
	}
	var result gen.UserSummary
	denied := false
	err := app.transact(ctx, func(tx *store.Tx, log *auditLog) error {
		u, err := tx.Catalog.User.Get(ctx, userID)
		if ent.IsNotFound(err) {
			return problem(404, "not_found", "No such user.")
		}
		if err != nil {
			return err
		}
		if (u.Kind == user.KindService) != (target == user.RoleService) {
			return problem(422, "validation_failed", "Service accounts hold only the Service role.")
		}
		// IAM-073 depends on the target's current role, which the route
		// authoriser does not see.
		if (privilegedRoles[target] || privilegedRoles[u.Role]) && principal.Role != string(user.RoleOwner) {
			denied = true
			return nil
		}
		if u.Role == target {
			result, err = userSummary(u)
			return err
		}
		if u.Role == user.RoleOwner {
			owners, err := tx.Catalog.User.Query().
				Where(user.RoleEQ(user.RoleOwner), user.DisabledEQ(false), user.KindEQ(user.KindHuman)).Count(ctx)
			if err != nil {
				return err
			}
			if owners <= 1 {
				return problem(409, "last_owner", "At least one Owner must remain.")
			}
		}
		before := u.Role
		if u, err = tx.Catalog.User.UpdateOne(u).SetRole(target).Save(ctx); err != nil {
			return err
		}
		if u, err = bumpPrincipal(ctx, tx.Catalog, u); err != nil {
			return err
		}
		record := userTarget(u)
		record.action, record.outcome = "role.assigned", auditevent.OutcomeOk
		record.diff = map[string]any{"before": map[string]any{"role": before}, "after": map[string]any{"role": target}, "source": "manual"}
		if err := log.record(record); err != nil {
			return err
		}
		result, err = userSummary(u)
		return err
	})
	if err == nil && denied {
		if err := app.AuditDenied(ctx, "setUserRole", "user:update"); err != nil {
			return gen.UserSummary{}, err
		}
		return gen.UserSummary{}, problem(403, "forbidden", "Only an Owner may assign, remove or change Owner and Admin roles.")
	}
	return result, err
}
