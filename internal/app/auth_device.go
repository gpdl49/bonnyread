package app

import (
	"context"
	"crypto/subtle"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	entsql "entgo.io/ent/dialect/sql"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/devicecredential"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

const (
	devicePrefix       = "brd_"
	deviceIdleLifetime = 90 * 24 * time.Hour
)

func (app *App) issueLocalDevice(ctx context.Context, tx *store.Tx, log *identity.AuditSink, u *ent.User, device httpapi.LocalDevice) (string, error) {
	return app.issueDevice(ctx, tx, log, u, device.Name, "local_endpoint", nil)
}

// issueDevice creates a device credential for u, optionally capped (IAM-051),
// and records `pairing.claimed` with the pairing method.
func (app *App) issueDevice(ctx context.Context, tx *store.Tx, log *identity.AuditSink, u *ent.User, name, method string, permissionCap []string) (string, error) {
	id, secret, err := newBearerSecret()
	if err != nil {
		return "", err
	}
	now := app.now().UTC()
	if err := tx.Catalog.DeviceCredential.Create().SetID(id).SetUserID(u.ID).SetName(name).SetCap(permissionCap).
		SetSecretHash(bearerSecretHash(secret)).SetHint(secret[:4]).SetCreatedAt(now).SetLastUsedAt(now).
		SetPrincipalVersion(u.PrincipalVersion).Exec(ctx); err != nil {
		return "", err
	}
	diff := map[string]any{"method": method}
	if permissionCap != nil {
		diff["cap"] = permissionCap
	}
	if err := log.Record(identity.AuditRecord{
		Action: "pairing.claimed", TargetType: "device", TargetID: id, Outcome: auditevent.OutcomeOk,
		ActorUser: u, ActorCredential: id, ActorCredentialKind: auditevent.ActorCredentialKindDevice,
		Diff: diff,
	}); err != nil {
		return "", err
	}
	return devicePrefix + id + "_" + secret, nil
}

func (app *App) authenticateDevice(ctx context.Context, value string) (access.Principal, error) {
	id, secret, ok := parseBearer(value, devicePrefix)
	if !ok {
		return access.Principal{}, nil
	}
	device, err := app.store.Catalog.DeviceCredential.Get(ctx, id)
	if ent.IsNotFound(err) {
		return access.Principal{}, nil
	}
	if err != nil {
		return access.Principal{}, err
	}
	if subtle.ConstantTimeCompare(device.SecretHash, bearerSecretHash(secret)) != 1 {
		return access.Principal{}, nil
	}
	// Check the current credential and principal versions together so a
	// concurrent assignment change does not make a valid device look revoked.
	u, err := app.store.Catalog.User.Query().Where(user.KindEQ(user.KindHuman), user.DisabledEQ(false), func(q *entsql.Selector) {
		devices := entsql.Table(devicecredential.Table)
		q.Join(devices).On(q.C(user.FieldID), devices.C(devicecredential.FieldUserID))
		q.Where(entsql.EQ(devices.C(devicecredential.FieldID), id))
		q.Where(entsql.IsNull(devices.C(devicecredential.FieldRevokedAt)))
		q.Where(entsql.ColumnsEQ(q.C(user.FieldPrincipalVersion), devices.C(devicecredential.FieldPrincipalVersion)))
	}).Only(ctx)
	if ent.IsNotFound(err) {
		return access.Principal{}, problem(401, "credential_revoked", "The device credential was revoked.")
	}
	if err != nil {
		return access.Principal{}, err
	}
	now := app.now().UTC()
	if !now.Before(device.LastUsedAt.Add(deviceIdleLifetime)) {
		return access.Principal{}, problem(401, "credential_expired", "The device credential expired.")
	}
	if now.Sub(device.LastUsedAt) >= time.Minute {
		if err := app.store.Catalog.DeviceCredential.Update().
			Where(devicecredential.IDEQ(id), devicecredential.RevokedAtIsNil(), devicecredential.LastUsedAtLTE(now.Add(-time.Minute))).
			SetLastUsedAt(now).Exec(ctx); err != nil {
			return access.Principal{}, err
		}
	}
	principal, err := app.principalFor(ctx, u, access.CredentialDevice, id)
	if err != nil {
		return access.Principal{}, err
	}
	if device.Cap != nil {
		principal.Cap = append([]string{}, device.Cap...)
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

func revokeDevices(ctx context.Context, client *ent.Client, userID string, now time.Time) error {
	return client.DeviceCredential.Update().Where(devicecredential.UserIDEQ(userID), devicecredential.RevokedAtIsNil()).
		SetRevokedAt(now).Exec(ctx)
}
