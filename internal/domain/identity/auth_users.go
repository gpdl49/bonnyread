package identity

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/apikey"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/devicecredential"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/loginchallenge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/session"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/totprecoverycode"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// GetPrincipal describes the caller, its effective permissions and its TOTP
// state, including whether IAM-024 applies.
func (app *Service) GetPrincipal(ctx context.Context) (PrincipalInfo, error) {
	principal := app.metadata(ctx).Principal
	u, err := app.CurrentUser(ctx, app.store.Catalog)
	if err != nil {
		return PrincipalInfo{}, err
	}
	summary, err := userSummary(u)
	if err != nil {
		return PrincipalInfo{}, err
	}
	enrolled, err := TotpEnrolled(ctx, app.store.Catalog, u.ID)
	if err != nil {
		return PrincipalInfo{}, err
	}
	remaining, err := app.store.Catalog.TotpRecoveryCode.Query().
		Where(totprecoverycode.UserIDEQ(u.ID), totprecoverycode.UsedAtIsNil()).Count(ctx)
	if err != nil {
		return PrincipalInfo{}, err
	}
	rows, err := LoadAssignments(ctx, app.store.Catalog, u.ID)
	if err != nil {
		return PrincipalInfo{}, err
	}
	_, permissions := access.ScopedAssignments(u, rows)
	if principal.Cap != nil {
		grants := permissions
		permissions = []string{}
		for _, perm := range principal.Cap {
			if access.Allows(grants, perm) {
				permissions = append(permissions, perm)
			}
		}
	}
	body := PrincipalInfo{
		User: summary, CredentialKind: PrincipalCredentialKind(principal.CredentialKind),
		Permissions: append([]string{}, permissions...), Assignments: assignmentBodies(rows), LoopbackOnly: app.loopbackOnly(),
	}
	body.Totp.Enrolled = enrolled
	body.Totp.Required = app.totpRequired(u)
	body.Totp.EnrolmentRequired = body.Totp.Required && !enrolled
	body.Totp.RecoveryCodesRemaining = remaining
	return body, nil
}

var privilegedRoles = map[user.Role]bool{user.RoleOwner: true, user.RoleAdmin: true}

// deniedError is a rule of IAM-073 refusing the caller. It is returned from
// inside a transaction, so the change rolls back, and is then recorded as a
// denied request and answered with 403 forbidden.
type DeniedError struct{ Detail string }

func (e *DeniedError) Error() string { return e.Detail }

// userChange runs work in one transaction with the caller's current user row,
// and turns a deniedError into an audited 403.
func (app *Service) UserChange(ctx context.Context, permission string, work func(*store.Tx, *AuditSink, *ent.User) error) error {
	err := app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
		actor, err := app.ActingUser(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		return work(tx, log, actor)
	})
	var denied *DeniedError
	if errors.As(err, &denied) {
		if err := app.auditTransact.Denied(ctx, app.metadata(ctx).Operation, permission); err != nil {
			return err
		}
		return problem(403, "forbidden", denied.Detail)
	}
	return err
}

// actingUser loads the caller inside the transaction. Rules depend on the
// caller's role at commit time, not when the request was authenticated, so
// a concurrent change to the caller (disable, demotion) is seen here: a
// disabled caller, or a session older than the caller's principal_version,
// is refused with 401.
func (app *Service) ActingUser(ctx context.Context, client *ent.Client) (*ent.User, error) {
	actor, err := app.CurrentUser(ctx, client)
	if err != nil {
		return nil, err
	}
	if actor.Disabled {
		return nil, problem(401, "unauthenticated", "A valid session is required.")
	}
	principal := app.metadata(ctx).Principal
	if principal.CredentialKind == access.CredentialSession {
		row, err := client.Session.Get(ctx, principal.CredentialID)
		if ent.IsNotFound(err) {
			return nil, problem(401, "unauthenticated", "A valid session is required.")
		}
		if err != nil {
			return nil, err
		}
		if row.PrincipalVersion != actor.PrincipalVersion {
			return nil, problem(401, "credential_revoked", "The account changed; sign in again.")
		}
	}
	return actor, nil
}

// CheckActsOn applies IAM-073: only an Owner may act on an Owner.
func CheckActsOn(actor, target *ent.User) error {
	if target.Role == user.RoleOwner && actor.Role != user.RoleOwner {
		return &DeniedError{Detail: "Only an Owner may change an Owner."}
	}
	return nil
}

// checkOwnerRemains fails with 409 last_owner when target is the last enabled
// Owner (IAM-014). Transactions on the catalog are serialised (one writer,
// BEGIN IMMEDIATE), so two concurrent removals cannot both pass.
func checkOwnerRemains(ctx context.Context, client *ent.Client, target *ent.User) error {
	if target.Role != user.RoleOwner || target.Disabled {
		return nil
	}
	owners, err := client.User.Query().
		Where(user.RoleEQ(user.RoleOwner), user.DisabledEQ(false), user.KindEQ(user.KindHuman)).Count(ctx)
	if err != nil {
		return err
	}
	if owners <= 1 {
		return problem(409, "last_owner", "At least one Owner must remain.")
	}
	return nil
}

func LoadUser(ctx context.Context, client *ent.Client, id string) (*ent.User, error) {
	u, err := client.User.Get(ctx, id)
	if ent.IsNotFound(err) {
		return nil, problem(404, "not_found", "No such user.")
	}
	return u, err
}

// SetUserRole replaces the user's manual assignments with one unscoped
// assignment of a built-in role (IAM-073, IAM-014). The change, the
// principal_version bump (IAM-016) and `role.assigned` commit together.
func (app *Service) SetUserRole(ctx context.Context, userID string, role Role) (UserSummary, error) {
	target := user.Role(role)
	if err := user.RoleValidator(target); err != nil {
		return UserSummary{}, problem(422, "validation_failed", "Unknown role.")
	}
	var result UserSummary
	err := app.UserChange(ctx, "user:update", func(tx *store.Tx, log *AuditSink, actor *ent.User) error {
		u, err := LoadUser(ctx, tx.Catalog, userID)
		if err != nil {
			return err
		}
		if (u.Kind == user.KindService) != (target == user.RoleService) {
			return problem(422, "validation_failed", "Service accounts hold only the Service role.")
		}
		// IAM-073 depends on the target's current role, which the route
		// authoriser does not see.
		if (privilegedRoles[target] || privilegedRoles[u.Role]) && actor.Role != user.RoleOwner {
			return &DeniedError{Detail: "Only an Owner may assign, remove or change Owner and Admin roles."}
		}
		rows, err := LoadAssignments(ctx, tx.Catalog, u.ID)
		if err != nil {
			return err
		}
		spec := DefaultAssignment(target)
		if len(rows) == 1 && spec.Matches(rows[0]) {
			result, err = userSummary(u)
			return err
		}
		if err := checkServiceScope(ctx, tx.Catalog, actor, u, spec); err != nil {
			return err
		}
		// Every manual assignment is replaced; one that is privileged needs an
		// Owner (IAM-073) and one that makes the user an Owner must leave
		// another Owner (IAM-014).
		manual := slices.DeleteFunc(rows, func(row *ent.RoleAssignment) bool { return row.Source != roleassignment.SourceManual })
		for _, row := range manual {
			if privilegedRoles[user.Role(row.Role)] && actor.Role != user.RoleOwner {
				return &DeniedError{Detail: "Only an Owner may assign, remove or change Owner and Admin roles."}
			}
		}
		if target != user.RoleOwner {
			if err := checkOwnerRemains(ctx, tx.Catalog, u); err != nil {
				return err
			}
		}
		before := u.Role
		for _, row := range manual {
			if err := tx.Catalog.RoleAssignment.DeleteOne(row).Exec(ctx); err != nil {
				return err
			}
		}
		row, err := CreateAssignment(ctx, log, u, spec, actor.ID, false)
		if err != nil {
			return err
		}
		if u, err = app.ChangedPrincipal(ctx, log, u); err != nil {
			return err
		}
		removed := make([]map[string]any, 0, len(manual))
		for _, row := range manual {
			removed = append(removed, AssignmentDiff(row))
		}
		record := UserTarget(u)
		record.Action, record.Outcome = "role.assigned", auditevent.OutcomeOk
		record.Diff = map[string]any{
			"before": map[string]any{"role": before, "assignments": removed},
			"after":  map[string]any{"role": u.Role, "assignments": []map[string]any{AssignmentDiff(row)}}, "source": "manual",
		}
		if err := log.Record(record); err != nil {
			return err
		}
		result, err = userSummary(u)
		return err
	})
	return result, err
}

// validUsername applies IAM-013: 1–64 characters, no control characters and
// no surrounding spaces. Uniqueness is checked on the folded form.
func ValidUsername(name string) error {
	if !utf8.ValidString(name) || strings.TrimSpace(name) != name {
		return problem(422, "validation_failed", "A username may not start or end with a space.")
	}
	if count := utf8.RuneCountInString(name); count < 1 || count > 64 {
		return problem(422, "validation_failed", "A username has 1 to 64 characters.")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return problem(422, "validation_failed", "A username may not contain control characters.")
		}
	}
	return nil
}

func userBody(u *ent.User, assignments []*ent.RoleAssignment) (User, error) {
	id, err := uuid.Parse(u.ID)
	if err != nil {
		return User{}, err
	}
	return User{
		Id: uuid.UUID(id), Username: u.Username, Kind: UserKind(u.Kind), Role: Role(u.Role),
		Assignments: assignmentBodies(assignments),
		Disabled:    u.Disabled, CreatedAt: u.CreatedAt.UTC(), LastLoginAt: nullableTime(u.LastLoginAt),
	}, nil
}

// loadUserBody reads u's assignments with client and returns its body.
func loadUserBody(ctx context.Context, client *ent.Client, u *ent.User) (User, error) {
	rows, err := LoadAssignments(ctx, client, u.ID)
	if err != nil {
		return User{}, err
	}
	return userBody(u, rows)
}

// ListUsers lists every user by folded username.
func (app *Service) ListUsers(ctx context.Context) ([]User, error) {
	users, err := app.store.Catalog.User.Query().Order(ent.Asc(user.FieldUsernameFolded)).All(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := app.store.Catalog.RoleAssignment.Query().Order(ent.Asc(roleassignment.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	byUser := map[string][]*ent.RoleAssignment{}
	for _, row := range rows {
		byUser[row.UserID] = append(byUser[row.UserID], row)
	}
	items := make([]User, 0, len(users))
	for _, u := range users {
		body, err := userBody(u, byUser[u.ID])
		if err != nil {
			return nil, err
		}
		items = append(items, body)
	}
	return items, nil
}

// CreateUser adds a human user with a password and a built-in role
// (IAM-010, IAM-013). Only an Owner may create an Owner or an Admin
// (IAM-073).
func (app *Service) CreateUser(ctx context.Context, input UserInput) (User, error) {
	role := user.Role(input.Role)
	if err := ValidUsername(input.Username); err != nil {
		return User{}, err
	}
	if user.RoleValidator(role) != nil || role == user.RoleService {
		return User{}, problem(422, "validation_failed", "Choose a built-in role other than Service.")
	}
	password := deref(input.Password)
	if err := app.CheckPasswordPolicy(ctx, password); err != nil {
		return User{}, err
	}
	// Hash before the transaction, so the slow hash does not hold the writer.
	hash, err := app.passwordHash.newHash(password)
	if err != nil {
		return User{}, err
	}
	var result User
	err = app.UserChange(ctx, "user:create", func(tx *store.Tx, log *AuditSink, actor *ent.User) error {
		if privilegedRoles[role] && actor.Role != user.RoleOwner {
			return &DeniedError{Detail: "Only an Owner may create an Owner or an Admin."}
		}
		folded := FoldUsername(input.Username)
		taken, err := tx.Catalog.User.Query().Where(user.UsernameFoldedEQ(folded)).Exist(ctx)
		if err != nil {
			return err
		}
		if taken {
			return problem(409, "conflict", "A user with this name already exists.")
		}
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		u, err := tx.Catalog.User.Create().SetID(id.String()).SetKind(user.KindHuman).SetUsername(input.Username).
			SetUsernameFolded(folded).SetRole(role).SetPasswordHash(hash).SetCreatedBy(actor.ID).Save(ctx)
		if ent.IsConstraintError(err) {
			return problem(409, "conflict", "A user with this name already exists.")
		}
		if err != nil {
			return err
		}
		if _, err := CreateAssignment(ctx, log, u, DefaultAssignment(role), actor.ID, false); err != nil {
			return err
		}
		record := UserTarget(u)
		record.Action, record.Outcome = "user.created", auditevent.OutcomeOk
		record.Diff = map[string]any{"after": map[string]any{"kind": "human", "role": role, "disabled": false}}
		if err := log.Record(record); err != nil {
			return err
		}
		result, err = loadUserBody(ctx, tx.Catalog, u)
		return err
	})
	return result, err
}

// revokeCredentials deletes the user's sessions and pending sign-in
// challenges and revokes its device credentials and API keys, except the session keep. It returns
// the deleted session ids and the number of revoked keys.
func RevokeCredentials(ctx context.Context, client *ent.Client, userID, keep string, now time.Time) ([]string, int, error) {
	sessions, err := client.Session.Query().Where(session.UserIDEQ(userID), session.IDNEQ(keep)).IDs(ctx)
	if err != nil {
		return nil, 0, err
	}
	if _, err := client.Session.Delete().Where(session.UserIDEQ(u.ID), session.IDNEQ(keepSession)).Exec(ctx); err != nil {
		return nil, 0, err
	}
	if _, err := client.LoginChallenge.Delete().Where(loginchallenge.UserIDEQ(userID)).Exec(ctx); err != nil {
		return nil, 0, err
	}
	if err := revokeDevices(ctx, client, userID, now); err != nil {
		return nil, 0, err
	}
	keys, err := client.APIKey.Update().Where(apikey.UserIDEQ(userID), apikey.RevokedAtIsNil()).SetRevokedAt(now).Save(ctx)
	return sessions, keys, err
}

// DisableUser disables a user, revokes all its credentials and bumps its
// principal_version in one transaction (IAM-015), keeping one enabled Owner
// (IAM-014). The user's open event streams on this process close after
// `principal.changed` is delivered; other processes close them at the next
// heartbeat.
func (app *Service) DisableUser(ctx context.Context, userID string) (User, error) {
	var result User
	err := app.UserChange(ctx, "user:update", func(tx *store.Tx, log *AuditSink, actor *ent.User) error {
		u, err := LoadUser(ctx, tx.Catalog, userID)
		if err != nil {
			return err
		}
		if u.ID == actor.ID {
			return problem(422, "validation_failed", "You cannot disable your own account.")
		}
		if err := CheckActsOn(actor, u); err != nil {
			return err
		}
		if u.Disabled {
			result, err = loadUserBody(ctx, tx.Catalog, u)
			return err
		}
		if err := checkOwnerRemains(ctx, tx.Catalog, u); err != nil {
			return err
		}
		sessions, keys, err := RevokeCredentials(ctx, tx.Catalog, u.ID, "", time.Now().UTC())
		if err != nil {
			return err
		}
		if u, err = tx.Catalog.User.UpdateOne(u).SetDisabled(true).Save(ctx); err != nil {
			return err
		}
		if u, err = app.BumpPrincipal(ctx, log, u); err != nil {
			return err
		}
		log.AfterCommit(func() { app.closeSessions(log.Context(), sessions) })
		record := UserTarget(u)
		record.Action, record.Outcome = "user.disabled", auditevent.OutcomeOk
		record.Diff = map[string]any{
			"before": map[string]any{"disabled": false}, "after": map[string]any{"disabled": true},
			"revoked": map[string]any{"sessions": len(sessions), "apiKeys": keys},
		}
		if err := log.Record(record); err != nil {
			return err
		}
		result, err = loadUserBody(ctx, tx.Catalog, u)
		return err
	})
	return result, err
}

// EnableUser lets a disabled user sign in again. Credentials revoked when it
// was disabled stay revoked.
func (app *Service) EnableUser(ctx context.Context, userID string) (User, error) {
	var result User
	err := app.UserChange(ctx, "user:update", func(tx *store.Tx, log *AuditSink, actor *ent.User) error {
		u, err := LoadUser(ctx, tx.Catalog, userID)
		if err != nil {
			return err
		}
		if err := CheckActsOn(actor, u); err != nil {
			return err
		}
		if !u.Disabled {
			result, err = loadUserBody(ctx, tx.Catalog, u)
			return err
		}
		if u, err = tx.Catalog.User.UpdateOne(u).SetDisabled(false).Save(ctx); err != nil {
			return err
		}
		if u, err = app.BumpPrincipal(ctx, log, u); err != nil {
			return err
		}
		record := UserTarget(u)
		record.Action, record.Outcome = "user.enabled", auditevent.OutcomeOk
		record.Diff = map[string]any{"before": map[string]any{"disabled": true}, "after": map[string]any{"disabled": false}}
		if err := log.Record(record); err != nil {
			return err
		}
		result, err = loadUserBody(ctx, tx.Catalog, u)
		return err
	})
	return result, err
}

// SetUserPassword sets another human user's password (IAM-025 a), signs out
// all its sessions and bumps its principal_version, which also invalidates
// its API keys.
func (app *Service) SetUserPassword(ctx context.Context, userID, password string) error {
	if err := app.CheckPasswordPolicy(ctx, password); err != nil {
		return err
	}
	hash, err := app.passwordHash.newHash(password)
	if err != nil {
		return err
	}
	return app.UserChange(ctx, "user:update", func(tx *store.Tx, log *AuditSink, actor *ent.User) error {
		u, err := LoadUser(ctx, tx.Catalog, userID)
		if err != nil {
			return err
		}
		if u.ID == actor.ID {
			return problem(422, "validation_failed", "Change your own password with your current password.")
		}
		if u.Kind != user.KindHuman {
			return problem(422, "validation_failed", "Service accounts have no password.")
		}
		if err := CheckActsOn(actor, u); err != nil {
			return err
		}
		if _, err := tx.Catalog.LoginChallenge.Delete().Where(loginchallenge.UserIDEQ(u.ID)).Exec(ctx); err != nil {
			return err
		}
		u, signedOut, err := app.replacePassword(ctx, log, u, hash, "")
		if err != nil {
			return err
		}
		record := UserTarget(u)
		record.Action, record.Outcome = "auth.password.reset", auditevent.OutcomeOk
		record.Diff = map[string]any{"signedOutSessions": signedOut}
		return log.Record(record)
	})
}

// ChangePassword changes the caller's own password after verifying the
// current one. A wrong current password counts as a failed sign-in for the
// limiter (IAM-058). The caller's session stays valid; its other sessions
// end and its API keys stop working (principal_version bump).
func (app *Service) ChangePassword(ctx context.Context, current, replacement string) error {
	meta := app.metadata(ctx)
	u, err := app.ActingUser(ctx, app.store.Catalog)
	if err != nil {
		return err
	}
	if u.Kind != user.KindHuman || u.PasswordHash == "" {
		return problem(422, "validation_failed", "This account has no password.")
	}
	keys := ThrottleKeys(meta.IP, u.Username)
	retry, err := ThrottleRetry(ctx, app.store.Catalog, keys, app.now().UTC())
	if err != nil {
		return err
	}
	if retry > 0 {
		return Throttled(retry)
	}
	if err := app.CheckPasswordPolicy(ctx, replacement); err != nil {
		return err
	}
	ok, _, err := app.passwordHash.verify(ctx, u.PasswordHash, current)
	if err != nil {
		return err
	}
	if !ok {
		err := app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
			if err := ThrottleFail(ctx, tx.Catalog, keys, 1, app.now().UTC()); err != nil {
				return err
			}
			record := UserTarget(u)
			record.Action, record.Outcome = "auth.password.changed", auditevent.OutcomeDenied
			return log.Record(record)
		})
		if err != nil {
			return err
		}
		return problem(422, "validation_failed", "The current password is incorrect.")
	}
	hash, err := app.passwordHash.newHash(replacement)
	if err != nil {
		return err
	}
	verified := u.PasswordHash
	return app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
		u, err := app.ActingUser(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		if u.PasswordHash != verified {
			return problem(409, "conflict", "The password changed meanwhile; try again.")
		}
		u, signedOut, err := app.replacePassword(ctx, log, u, hash, meta.Principal.CredentialID)
		if err != nil {
			return err
		}
		if err := ThrottleClear(ctx, tx.Catalog, keys); err != nil {
			return err
		}
		record := UserTarget(u)
		record.Action, record.Outcome = "auth.password.changed", auditevent.OutcomeOk
		record.Diff = map[string]any{"signedOutSessions": signedOut}
		return log.Record(record)
	})
}

// replacePassword installs a hash, ends sessions other than keepSession,
// and uses the standard principal bump to revoke devices and publish the change.
func (app *Service) replacePassword(ctx context.Context, log *AuditSink, u *ent.User, hash, keepSession string) (*ent.User, int, error) {
	client := log.Tx().Catalog
	sessions, err := client.Session.Query().Where(session.UserIDEQ(u.ID), session.IDNEQ(keepSession)).IDs(ctx)
	if err != nil {
		return nil, 0, err
	}
	if _, err := client.Session.Delete().Where(session.UserIDEQ(u.ID), session.IDNEQ(keepSession)).Exec(ctx); err != nil {
		return nil, 0, err
	}
	u, err = client.User.UpdateOne(u).SetPasswordHash(hash).Save(ctx)
	if err != nil {
		return nil, 0, err
	}
	u, err = app.BumpPrincipal(ctx, log, u)
	if err != nil {
		return nil, 0, err
	}
	log.AfterCommit(func() { app.closeSessions(log.Context(), sessions) })
	return u, len(sessions), nil
}

// BumpPrincipal increments the user's principal_version (IAM-016) and keeps
// the acting session, if it belongs to the user, on the new version. Other
// sessions and the user's API keys are refused from their next request.
// It publishes `principal.changed` (ids and versions only) in the same
// transaction and, after the commit, closes this process's event streams of
// the user's now stale sessions; other processes close theirs at the next
// heartbeat, which re-resolves the credential.
func (app *Service) BumpPrincipal(ctx context.Context, log *AuditSink, u *ent.User) (*ent.User, error) {
	client := log.Tx().Catalog
	if err := revokeDevices(ctx, client, u.ID, time.Now().UTC()); err != nil {
		return nil, err
	}
	updated, err := client.User.UpdateOne(u).AddPrincipalVersion(1).SetUpdatedAt(time.Now().UTC()).Save(ctx)
	if err != nil {
		return nil, err
	}
	if err := PublishPrincipalChanged(ctx, log, updated); err != nil {
		return nil, err
	}
	keep := ""
	meta := app.metadata(ctx)
	if meta.Principal.CredentialKind == access.CredentialSession && meta.Principal.UserID == u.ID {
		keep = meta.Principal.CredentialID
		if err := client.Session.Update().Where(session.IDEQ(keep), session.UserIDEQ(u.ID)).
			SetPrincipalVersion(updated.PrincipalVersion).Exec(ctx); err != nil {
			return nil, err
		}
	}
	stale, err := client.Session.Query().Where(session.UserIDEQ(u.ID), session.IDNEQ(keep)).IDs(ctx)
	if err != nil {
		return nil, err
	}
	log.AfterCommit(func() { app.closeSessions(log.Context(), stale) })
	return updated, nil
}

// bumpRights increments the user's principal_version after a change to its
// role assignments (IAM-016) without signing it out: per F2 step 5 its
// sessions, API keys and pending sign-in challenges that were valid at the
// old version are carried to the new one, so they keep working with the new
// rights from their next request. Credentials already stale stay stale. The
// permission cache misses on the new version, and `principal.changed` closes
// the user's open event streams (API-062). Disabling a user still revokes
// everything (IAM-015).
func BumpRights(ctx context.Context, log *AuditSink, u *ent.User) (*ent.User, error) {
	client := log.Tx().Catalog
	before := u.PrincipalVersion
	updated, err := client.User.UpdateOne(u).AddPrincipalVersion(1).SetUpdatedAt(time.Now().UTC()).Save(ctx)
	if err != nil {
		return nil, err
	}
	after := updated.PrincipalVersion
	if err := client.Session.Update().Where(session.UserIDEQ(u.ID), session.PrincipalVersionEQ(before)).
		SetPrincipalVersion(after).Exec(ctx); err != nil {
		return nil, err
	}
	if err := client.APIKey.Update().Where(apikey.UserIDEQ(u.ID), apikey.PrincipalVersionEQ(before), apikey.RevokedAtIsNil()).
		SetPrincipalVersion(after).Exec(ctx); err != nil {
		return nil, err
	}
	if err := client.DeviceCredential.Update().Where(devicecredential.UserIDEQ(u.ID), devicecredential.PrincipalVersionEQ(before), devicecredential.RevokedAtIsNil()).
		SetPrincipalVersion(after).Exec(ctx); err != nil {
		return nil, err
	}
	if err := client.LoginChallenge.Update().Where(loginchallenge.UserIDEQ(u.ID), loginchallenge.PrincipalVersionEQ(before)).
		SetPrincipalVersion(after).Exec(ctx); err != nil {
		return nil, err
	}
	return updated, PublishPrincipalChanged(ctx, log, updated)
}

// publishPrincipalChanged publishes `principal.changed` (ids and versions
// only) in the transaction of the bump.
func PublishPrincipalChanged(ctx context.Context, log *AuditSink, u *ent.User) error {
	id, err := uuid.Parse(u.ID)
	if err != nil {
		return err
	}
	event := struct {
		PrincipalVersion int64     `json:"principalVersion"`
		Type             string    `json:"type"`
		UserID           uuid.UUID `json:"userId"`
	}{UserID: id, PrincipalVersion: u.PrincipalVersion, Type: "principal.changed"}
	return log.Tx().Publish(ctx, "system", "principal.changed", event)
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func revokeDevices(ctx context.Context, client *ent.Client, userID string, now time.Time) error {
	return client.DeviceCredential.Update().Where(devicecredential.UserIDEQ(userID), devicecredential.RevokedAtIsNil()).
		SetRevokedAt(now).Exec(ctx)
}
