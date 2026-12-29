package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	openapi_types "github.com/oapi-codegen/runtime/types"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/apikey"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

const (
	apiKeyPrefix         = "brk_"
	bearerIDLength       = 16                   // base32 of 10 random bytes
	bearerSecretLength   = 43                   // base64url of 32 random bytes
	defaultAPIKeyExpiry  = 365 * 24 * time.Hour // IAM-053
	apiKeyLastUsedWindow = time.Minute          // IAM-055
)

func newBearerSecret() (id, secret string, err error) {
	raw := make([]byte, 10)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	id = strings.ToLower(base32NoPad.EncodeToString(raw))
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", "", err
	}
	return id, base64.RawURLEncoding.EncodeToString(random), nil
}

func bearerSecretHash(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// parseBearer splits an API key or device bearer. The secret may contain `_`, so
// the parts are found by their fixed lengths.
func parseBearer(value, prefix string) (id, secret string, ok bool) {
	rest, found := strings.CutPrefix(value, prefix)
	if !found || len(rest) != bearerIDLength+1+bearerSecretLength || rest[bearerIDLength] != '_' {
		return "", "", false
	}
	return rest[:bearerIDLength], rest[bearerIDLength+1:], true
}

func (app *App) authenticateAPIKey(ctx context.Context, value string) (access.Principal, error) {
	id, secret, ok := parseBearer(value, apiKeyPrefix)
	if !ok {
		return access.Principal{}, nil
	}
	key, err := app.store.Catalog.APIKey.Get(ctx, id)
	if ent.IsNotFound(err) {
		return access.Principal{}, nil
	}
	if err != nil {
		return access.Principal{}, err
	}
	if subtle.ConstantTimeCompare(bearerSecretHash(secret), key.SecretHash) != 1 {
		return access.Principal{}, nil
	}
	now := time.Now().UTC()
	if key.RevokedAt != nil {
		return access.Principal{}, problem(401, "credential_revoked", "The API key was revoked.")
	}
	if key.ExpiresAt != nil && !now.Before(*key.ExpiresAt) {
		return access.Principal{}, problem(401, "credential_expired", "The API key expired.")
	}
	owner, err := app.store.Catalog.User.Get(ctx, key.UserID)
	if err != nil {
		return access.Principal{}, err
	}
	if owner.Disabled || owner.PrincipalVersion != key.PrincipalVersion {
		return access.Principal{}, problem(401, "credential_revoked", "The API key's owner changed; create a new key.")
	}
	if key.LastUsedAt == nil || now.Sub(*key.LastUsedAt) >= apiKeyLastUsedWindow {
		if err := app.store.Catalog.APIKey.UpdateOne(key).SetLastUsedAt(now).Exec(ctx); err != nil {
			return access.Principal{}, err
		}
	}
	principal, err := app.principalFor(ctx, owner, access.CredentialAPIKey, key.ID)
	if err != nil {
		return access.Principal{}, err
	}
	principal.Cap = append([]string{}, key.Permissions...)
	return principal, nil
}

// CreateAPIKey creates a key owned by the caller or by a new service account
// (IAM-051, IAM-054, IAM-074). Its permission list must be within the
// caller's effective permissions. The secret is returned only here.
func (app *App) CreateAPIKey(ctx context.Context, input gen.ApiKeyInput) (gen.ApiKeyCreated, error) {
	principal := httpapi.RequestMetaFrom(ctx).Principal
	var permissions []string
	switch {
	case input.Preset != nil && input.Permissions != nil:
		return gen.ApiKeyCreated{}, problem(422, "validation_failed", "Send a preset or a permission list, not both.")
	case input.Preset != nil:
		permissions = apiKeyPresets[*input.Preset]
	case input.Permissions != nil:
		permissions = *input.Permissions
	}
	if len(permissions) == 0 {
		return gen.ApiKeyCreated{}, problem(422, "validation_failed", "Choose a preset or at least one permission.")
	}
	for _, perm := range permissions {
		if !access.ValidPermission(perm) {
			return gen.ApiKeyCreated{}, problem(422, "validation_failed", "Unknown permission "+perm+".")
		}
		if !principal.Can(perm) {
			return gen.ApiKeyCreated{}, problem(422, "validation_failed", "A key cannot grant "+perm+", which you do not hold.")
		}
	}
	// A new service account starts with no role assignment and so no scope
	// (IAM-071 "Default scope: none"): its key can do nothing until someone
	// with user:update assigns it a scope, which must lie within their own
	// (IAM-074, CreateRoleAssignment). A key of the caller's own resolves
	// through the caller's scoped assignments.
	service := input.ServiceAccount != nil && *input.ServiceAccount
	never := input.NeverExpires != nil && *input.NeverExpires
	now := time.Now().UTC()
	var expires *time.Time
	switch {
	case never && !service:
		return gen.ApiKeyCreated{}, problem(422, "validation_failed", "Only service-account keys can be created without expiry.")
	case never && input.ExpiresAt != nil:
		return gen.ApiKeyCreated{}, problem(422, "validation_failed", "Send an expiry or neverExpires, not both.")
	case input.ExpiresAt != nil:
		if !input.ExpiresAt.After(now) {
			return gen.ApiKeyCreated{}, problem(422, "validation_failed", "The expiry must be in the future.")
		}
		value := input.ExpiresAt.UTC()
		expires = &value
	case !never:
		value := now.Add(defaultAPIKeyExpiry)
		expires = &value
	}
	if service && !principal.Can("user:create") {
		if err := app.AuditDenied(ctx, "createApiKey", "user:create"); err != nil {
			return gen.ApiKeyCreated{}, err
		}
		return gen.ApiKeyCreated{}, problem(403, "forbidden", "Creating a service account requires user:create.")
	}
	var created gen.ApiKeyCreated
	err := app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		creator, err := currentUser(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		owner := creator
		if service {
			if owner, err = createServiceAccount(ctx, tx.Catalog, log, creator, input.Name, permissions); err != nil {
				return err
			}
		}
		id, secret, err := newBearerSecret()
		if err != nil {
			return err
		}
		create := tx.Catalog.APIKey.Create().SetID(id).SetUserID(owner.ID).SetName(input.Name).
			SetSecretHash(bearerSecretHash(secret)).SetHint(secret[:4]).SetPermissions(permissions).
			SetPrincipalVersion(owner.PrincipalVersion).SetCreatedBy(creator.ID).SetCreatedAt(now).SetNillableExpiresAt(expires)
		key, err := create.Save(ctx)
		if err != nil {
			return err
		}
		diff := map[string]any{"kind": "api_key", "permissions": permissions, "serviceAccount": service, "expiresAt": nil}
		if expires != nil {
			diff["expiresAt"] = expires.Format(time.RFC3339)
		}
		if err := log.Record(identity.AuditRecord{
			Action: "credential.created", TargetType: "api_key", TargetID: key.ID, TargetName: key.Name,
			Outcome: auditevent.OutcomeOk, Diff: diff,
		}); err != nil {
			return err
		}
		body, err := apiKeyBody(key, owner)
		created = gen.ApiKeyCreated{ApiKey: body, Secret: apiKeyPrefix + id + "_" + secret}
		return err
	})
	return created, err
}

// createServiceAccount adds a service user named after the key (IAM-010,
// IAM-074) and records `user.created`. It has no role assignment, so it is
// authorised for nothing until one is added (IAM-071 "Default scope").
func createServiceAccount(ctx context.Context, client *ent.Client, log *identity.AuditSink, creator *ent.User, name string, permissions []string) (*ent.User, error) {
	folded := foldUsername(name)
	taken, err := client.User.Query().Where(user.UsernameFoldedEQ(folded)).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if taken {
		return nil, problem(409, "conflict", "A user with this name already exists; choose another key name.")
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	account, err := client.User.Create().SetID(id.String()).SetKind(user.KindService).SetUsername(name).
		SetUsernameFolded(folded).SetRole(user.RoleService).SetPermissions(permissions).SetCreatedBy(creator.ID).Save(ctx)
	if err != nil {
		return nil, err
	}
	record := userTarget(account)
	record.Action, record.Outcome = "user.created", auditevent.OutcomeOk
	record.Diff = map[string]any{"after": map[string]any{"kind": "service", "role": "service", "permissions": permissions, "assignments": []any{}}}
	return account, log.Record(record)
}

// canManageKeyOf reports whether the principal may act on keys of owner:
// its own always, others' with credential:<action>, and Owners' keys only as
// an Owner (IAM-056, IAM-071). The Owner-target rule depends on the target
// user, which the route authoriser does not see.
func canManageKeyOf(principal access.Principal, owner *ent.User, action string) bool {
	if owner.ID == principal.UserID {
		return true
	}
	if !principal.Can("credential:" + action) {
		return false
	}
	return owner.Role != user.RoleOwner || principal.Role == string(user.RoleOwner)
}

// ListAPIKeys lists the keys the caller may see, newest first. Secrets are
// never returned.
func (app *App) ListAPIKeys(ctx context.Context) ([]gen.ApiKey, error) {
	principal := httpapi.RequestMetaFrom(ctx).Principal
	query := app.store.Catalog.APIKey.Query()
	if !principal.Can("credential:read") {
		query.Where(apikey.UserIDEQ(principal.UserID))
	}
	keys, err := query.Order(ent.Desc(apikey.FieldCreatedAt), ent.Desc(apikey.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	owners := map[string]*ent.User{}
	for _, key := range keys {
		owners[key.UserID] = nil
	}
	ids := make([]string, 0, len(owners))
	for id := range owners {
		ids = append(ids, id)
	}
	users, err := app.store.Catalog.User.Query().Where(user.IDIn(ids...)).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, u := range users {
		owners[u.ID] = u
	}
	items := []gen.ApiKey{}
	for _, key := range keys {
		owner := owners[key.UserID]
		if owner == nil || !canManageKeyOf(principal, owner, "read") {
			continue
		}
		body, err := apiKeyBody(key, owner)
		if err != nil {
			return nil, err
		}
		items = append(items, body)
	}
	return items, nil
}

// RevokeAPIKey revokes a key the caller may manage. A key the caller may not
// see is reported as absent (API-021).
func (app *App) RevokeAPIKey(ctx context.Context, id string) error {
	principal := httpapi.RequestMetaFrom(ctx).Principal
	return app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		key, err := tx.Catalog.APIKey.Get(ctx, id)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		owner, err := tx.Catalog.User.Get(ctx, key.UserID)
		if err != nil {
			return err
		}
		if !canManageKeyOf(principal, owner, "delete") && key.CreatedBy != principal.UserID {
			if canManageKeyOf(principal, owner, "read") {
				return problem(403, "forbidden", "Revoking this key requires credential:delete.")
			}
			return problem(404, "not_found", "No such API key.")
		}
		if key.RevokedAt != nil {
			return nil
		}
		if err := tx.Catalog.APIKey.UpdateOne(key).SetRevokedAt(time.Now().UTC()).Exec(ctx); err != nil {
			return err
		}
		return log.Record(identity.AuditRecord{
			Action: "credential.revoked", TargetType: "api_key", TargetID: key.ID, TargetName: key.Name,
			Outcome: auditevent.OutcomeOk, Diff: map[string]any{"kind": "api_key", "owner": owner.ID},
		})
	})
}

func apiKeyBody(key *ent.APIKey, owner *ent.User) (gen.ApiKey, error) {
	summary, err := userSummary(owner)
	if err != nil {
		return gen.ApiKey{}, err
	}
	body := gen.ApiKey{
		Id: key.ID, Name: key.Name, Hint: key.Hint, Permissions: slices.Clone(key.Permissions), Owner: summary,
		CreatedAt: key.CreatedAt.UTC(), LastUsedAt: nullableTime(key.LastUsedAt), ExpiresAt: nullableTime(key.ExpiresAt),
		RevokedAt: nullableTime(key.RevokedAt),
	}
	return body, nil
}

func nullableTime(value *time.Time) nullable.Nullable[time.Time] {
	if value == nil {
		return nullable.NewNullNullable[time.Time]()
	}
	return nullable.NewNullableWithValue(value.UTC())
}

func userSummary(u *ent.User) (gen.UserSummary, error) {
	id, err := uuid.Parse(u.ID)
	if err != nil {
		return gen.UserSummary{}, err
	}
	return gen.UserSummary{Id: openapi_types.UUID(id), Username: u.Username, Kind: gen.UserSummaryKind(u.Kind), Role: gen.Role(u.Role)}, nil
}

// expiringServiceKeys lists unrevoked API keys of service accounts that
// expire before the given time, for the IAM-053 health check.
func (app *App) expiringServiceKeys(ctx context.Context, before time.Time) ([]health.ExpiringCredential, error) {
	keys, err := app.store.Catalog.APIKey.Query().
		Where(apikey.RevokedAtIsNil(), apikey.ExpiresAtNotNil(), apikey.ExpiresAtLT(before.UTC())).
		Order(ent.Asc(apikey.FieldExpiresAt), ent.Asc(apikey.FieldID)).All(ctx)
	if err != nil || len(keys) == 0 {
		return nil, err
	}
	ids := make([]string, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, key.UserID)
	}
	accounts, err := app.store.Catalog.User.Query().Where(user.IDIn(ids...), user.KindEQ(user.KindService)).All(ctx)
	if err != nil {
		return nil, err
	}
	owners := make(map[string]string, len(accounts))
	for _, account := range accounts {
		owners[account.ID] = account.Username
	}
	var out []health.ExpiringCredential
	for _, key := range keys {
		if owner, ok := owners[key.UserID]; ok {
			out = append(out, health.ExpiringCredential{ID: key.ID, Name: key.Name, Owner: owner, ExpiresAt: key.ExpiresAt.UTC()})
		}
	}
	return out, nil
}
