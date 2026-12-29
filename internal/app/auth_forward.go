package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	identityservice "github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/forwardauthsettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/groupmappingrule"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
	"github.com/gpdl49/bonnyread/internal/platform/store/schema"
)

var errForwardNoRole = errors.New("forward-auth user has no role")

const (
	forwardAuthSettingsID = "forward_auth"
	forwardAuthProvider   = "forward_auth"
	// forwardAuthRefresh bounds how long a node uses settings another node
	// changed, like the permission cache (IAM-016).
	forwardAuthRefresh = 5 * time.Second
	// forwardAuthLoginAudit spaces the per-user `auth.login` events
	// (IAM-049) and the audited refusals of one subject.
	forwardAuthLoginAudit = 24 * time.Hour
)

// forwardAuthState holds TRUSTED_PROXIES and the cached forward-auth
// settings (IAM-045–IAM-049).
type forwardAuthState struct {
	proxies    []netip.Prefix
	policy     atomic.Pointer[httpapi.ForwardAuthPolicy]
	loadedAt   atomic.Int64
	refreshing atomic.Bool
	// resolved caches successful assertions for forwardAuthRefresh, so a
	// burst of requests does one group sync.
	mu       sync.Mutex
	resolved map[string]forwardResolution
	refused  map[string]time.Time
}

type forwardResolution struct {
	userID  string
	version int64
	expires time.Time
}

// ParseTrustedProxies parses TRUSTED_PROXIES: CIDRs or addresses separated
// by commas or spaces (DEP-061).
func ParseTrustedProxies(value string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, field := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		if prefix, err := netip.ParsePrefix(field); err == nil {
			out = append(out, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(field)
		if err != nil {
			return nil, fmt.Errorf("TRUSTED_PROXIES: %q is not a CIDR or IP address", field)
		}
		out = append(out, netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen()))
	}
	return out, nil
}

func (app *App) setupForwardAuth(ctx context.Context, proxies []netip.Prefix) error {
	app.forward.proxies = proxies
	return app.reloadForwardAuth(ctx)
}

func (app *App) reloadForwardAuth(ctx context.Context) error {
	row, err := app.store.Catalog.ForwardAuthSettings.Get(ctx, forwardAuthSettingsID)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	policy := httpapi.ForwardAuthPolicy{TrustedProxies: app.forward.proxies, UserHeader: "Remote-User",
		GroupsHeader: "Remote-Groups", EmailHeader: "Remote-Email", NameHeader: "Remote-Name"}
	if row != nil {
		policy.UserHeader, policy.GroupsHeader, policy.EmailHeader, policy.NameHeader =
			row.UserHeader, row.GroupsHeader, row.EmailHeader, row.NameHeader
		// IAM-046: never honour headers without a trusted proxy, even if a
		// stored setting says enabled.
		policy.Enabled = row.Enabled && len(app.forward.proxies) > 0
	}
	app.forward.policy.Store(&policy)
	app.forward.loadedAt.Store(time.Now().UnixNano())
	return nil
}

// ForwardAuthPolicy returns the cached policy and refreshes it in the
// background when it is older than forwardAuthRefresh.
func (app *App) ForwardAuthPolicy() httpapi.ForwardAuthPolicy {
	policy := app.forward.policy.Load()
	if policy == nil {
		return httpapi.ForwardAuthPolicy{TrustedProxies: app.forward.proxies}
	}
	if time.Since(time.Unix(0, app.forward.loadedAt.Load())) > forwardAuthRefresh && app.forward.refreshing.CompareAndSwap(false, true) {
		go func() {
			defer app.forward.refreshing.Store(false)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = app.reloadForwardAuth(ctx)
		}()
	}
	return *policy
}

func forwardCacheKey(a httpapi.ForwardAuthAssertion) string {
	groups := slices.Clone(a.Groups)
	slices.Sort(groups)
	sum := sha256.Sum256([]byte(a.User + "\x00" + strings.Join(groups, "\x1f") + "\x00" + a.Email + "\x00" + a.Name))
	return hex.EncodeToString(sum[:])
}

// AuthenticateForwardAuth resolves a trusted proxy's assertion (IAM-047,
// IAM-048). It never authenticates an Owner, never creates one, and only
// maps groups through forward_auth rules, which cannot assign Owner or
// Admin. Refusals return an unauthenticated principal.
func (app *App) AuthenticateForwardAuth(ctx context.Context, assertion httpapi.ForwardAuthAssertion) (access.Principal, error) {
	if len(assertion.User) > 256 {
		return access.Principal{}, nil
	}
	key := forwardCacheKey(assertion)
	now := app.clock()
	app.forward.mu.Lock()
	cached, ok := app.forward.resolved[key]
	app.forward.mu.Unlock()
	if ok && now.Before(cached.expires) {
		u, err := app.store.Catalog.User.Get(ctx, cached.userID)
		if err != nil && !ent.IsNotFound(err) {
			return access.Principal{}, err
		}
		if err == nil && !u.Disabled && u.PrincipalVersion == cached.version && u.Role != user.RoleOwner {
			return app.credentials.PrincipalFor(ctx, u, httpapi.CredentialForwardAuth, "")
		}
	}
	var u *ent.User
	var refusal string
	err := app.auditTransact(ctx, func(tx *store.Tx, log *identityservice.AuditSink) error {
		var err error
		u, err = app.forwardSignIn(ctx, tx, log, assertion)
		if errors.Is(err, errForwardNoRole) {
			refusal = "no_role"
			return nil
		}
		return err
	})
	var denied *oidcDenial
	if errors.As(err, &denied) {
		refusal, u = denied.code, denied.user
	} else if err != nil {
		return access.Principal{}, err
	}
	if refusal != "" {
		return access.Principal{}, app.forwardRefused(ctx, assertion.User, u, refusal)
	}
	app.forward.mu.Lock()
	if app.forward.resolved == nil || len(app.forward.resolved) > 10_000 {
		app.forward.resolved = map[string]forwardResolution{}
	}
	app.forward.resolved[key] = forwardResolution{userID: u.ID, version: u.PrincipalVersion, expires: now.Add(forwardAuthRefresh)}
	app.forward.mu.Unlock()
	return app.credentials.PrincipalFor(ctx, u, httpapi.CredentialForwardAuth, "")
}

// forwardRefused audits a refused assertion at most once a day per subject
// and reason, since a proxy repeats it on every request.
func (app *App) forwardRefused(ctx context.Context, subject string, u *ent.User, reason string) error {
	key := subject + "\x00" + reason
	now := app.clock()
	app.forward.mu.Lock()
	if app.forward.refused == nil || len(app.forward.refused) > 10_000 {
		app.forward.refused = map[string]time.Time{}
	}
	last, seen := app.forward.refused[key]
	if !seen || now.Sub(last) >= forwardAuthLoginAudit {
		app.forward.refused[key] = now
	}
	app.forward.mu.Unlock()
	if seen && now.Sub(last) < forwardAuthLoginAudit {
		return nil
	}
	return app.auditTransact(ctx, func(_ *store.Tx, log *identityservice.AuditSink) error {
		record := identityservice.AuditRecord{TargetType: "user"}
		if u != nil {
			record = identityservice.UserTarget(u)
		}
		record.Action, record.Outcome = "auth.login", auditevent.OutcomeDenied
		record.Diff = map[string]any{"method": "forward_auth", "reason": reason}
		return log.Record(record)
	})
}

func (app *App) forwardSignIn(ctx context.Context, tx *store.Tx, log *identityservice.AuditSink, a httpapi.ForwardAuthAssertion) (*ent.User, error) {
	client := tx.Catalog
	settings, err := client.ForwardAuthSettings.Get(ctx, forwardAuthSettingsID)
	if ent.IsNotFound(err) || (err == nil && !settings.Enabled) {
		return nil, &oidcDenial{code: "disabled"}
	}
	if err != nil {
		return nil, err
	}
	ident, err := client.Identity.Query().Where(identity.ProviderEQ(forwardAuthProvider), identity.SubjectEQ(a.User)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	var u *ent.User
	created := false
	switch {
	case ident != nil:
		if ident.Disabled {
			return nil, &oidcDenial{code: "disabled"}
		}
		if u, err = client.User.Get(ctx, ident.UserID); err != nil {
			return nil, err
		}
	case settings.MatchByUsername:
		u, err = client.User.Query().Where(user.UsernameFoldedEQ(identityservice.FoldUsername(a.User)), user.KindEQ(user.KindHuman)).Only(ctx)
		if ent.IsNotFound(err) && settings.Jit {
			break
		}
		if ent.IsNotFound(err) {
			return nil, &oidcDenial{code: "not_provisioned"}
		}
		if err != nil {
			return nil, err
		}
	case settings.Jit:
	default:
		return nil, &oidcDenial{code: "not_provisioned"}
	}
	if u == nil {
		// JIT: never an Owner (IAM-048). The role follows the assignments.
		if u, err = provisionUser(ctx, client, log, provisioning{username: a.User, fallbackPrefix: "proxy", fallbackSeed: a.User,
			createdBy: forwardAuthProvider, system: forwardAuthProvider, label: forwardAuthProvider}, user.RoleViewer); err != nil {
			return nil, err
		}
		created = true
	}
	if u.Kind != user.KindHuman || u.Disabled {
		return nil, &oidcDenial{code: "disabled", user: u}
	}
	if u.Role == user.RoleOwner {
		return nil, &oidcDenial{code: "owner_refused", user: u}
	}
	now := app.now().UTC()
	if ident == nil {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, err
		}
		if ident, err = client.Identity.Create().SetID(id.String()).SetUserID(u.ID).SetProvider(forwardAuthProvider).
			SetSubject(a.User).SetClaims(forwardClaims(a)).SetCreatedAt(now).Save(ctx); err != nil {
			return nil, err
		}
		record := identityservice.UserTarget(u)
		record.Action, record.Outcome, record.System = "identity.linked", auditevent.OutcomeOk, forwardAuthProvider
		record.Diff = map[string]any{"provider": forwardAuthProvider}
		if err := log.Record(record); err != nil {
			return nil, err
		}
	}
	var defaultRole *user.Role
	if settings.DefaultRole != nil {
		defaultRole = new(user.Role(*settings.DefaultRole))
	}
	changed, err := syncGroupRules(ctx, client, log, u, groupSync{rules: groupmappingrule.ProviderForwardAuth,
		source: roleassignment.SourceForwardAuthGroup, defaultRole: defaultRole, defaultScope: settings.DefaultScope,
		label: forwardAuthProvider, system: forwardAuthProvider}, a.Groups)
	if err != nil {
		return nil, err
	}
	if changed || created {
		if u, err = app.credentials.ChangedPrincipal(ctx, log, u); err != nil {
			return nil, err
		}
	}
	count, err := client.RoleAssignment.Query().Where(roleassignment.UserIDEQ(u.ID)).Count(ctx)
	if err != nil {
		return nil, err
	}
	if count == 0 {
		if created {
			return nil, &oidcDenial{code: "no_role"}
		}
		// Keep the removals of an existing user and refuse (IAM-035).
		return u, errForwardNoRole
	}
	if ident.LastVerifiedAt == nil || now.Sub(*ident.LastVerifiedAt) >= forwardAuthLoginAudit {
		// IAM-049: the first request of each 24-hour period is a login.
		if err := client.Identity.UpdateOne(ident).SetLastVerifiedAt(now).SetClaims(forwardClaims(a)).Exec(ctx); err != nil {
			return nil, err
		}
		if err := client.User.UpdateOne(u).SetLastLoginAt(now).Exec(ctx); err != nil {
			return nil, err
		}
		record := identityservice.UserTarget(u)
		record.Action, record.Outcome = "auth.login", auditevent.OutcomeOk
		record.Diff = map[string]any{"method": forwardAuthProvider}
		record.ActorUser = u
		if err := log.Record(record); err != nil {
			return nil, err
		}
	}
	return u, nil
}

func forwardClaims(a httpapi.ForwardAuthAssertion) map[string]any {
	claims := map[string]any{"user": a.User, "groups": identityservice.NonNil(a.Groups)}
	if a.Email != "" {
		claims["email"] = a.Email
	}
	if a.Name != "" {
		claims["name"] = a.Name
	}
	return claims
}

func (app *App) forwardAuthBody(ctx context.Context, client *ent.Client, row *ent.ForwardAuthSettings) (gen.ForwardAuthSettings, error) {
	body := gen.ForwardAuthSettings{UserHeader: "Remote-User", GroupsHeader: "Remote-Groups", EmailHeader: "Remote-Email",
		NameHeader: "Remote-Name", Version: 1, GroupRules: []gen.ForwardAuthGroupRule{}, TrustedProxies: []string{}}
	for _, prefix := range app.forward.proxies {
		body.TrustedProxies = append(body.TrustedProxies, prefix.String())
	}
	if row != nil {
		body.Enabled, body.UserHeader, body.GroupsHeader, body.EmailHeader, body.NameHeader =
			row.Enabled, row.UserHeader, row.GroupsHeader, row.EmailHeader, row.NameHeader
		body.MatchByUsername, body.Jit, body.Version = row.MatchByUsername, row.Jit, row.Version
		if row.DefaultRole != nil {
			role := gen.ForwardAuthRole(*row.DefaultRole)
			body.DefaultRole = &role
			scope := scopeBody(row.DefaultScope)
			body.DefaultScope = &scope
		}
	}
	rules, err := client.GroupMappingRule.Query().Where(groupmappingrule.ProviderEQ(groupmappingrule.ProviderForwardAuth)).
		Order(ent.Asc(groupmappingrule.FieldPosition)).All(ctx)
	if err != nil {
		return gen.ForwardAuthSettings{}, err
	}
	for _, rule := range rules {
		scope := scopeBody(rule.Scope)
		body.GroupRules = append(body.GroupRules, gen.ForwardAuthGroupRule{ClaimValue: rule.ClaimValue, Role: gen.ForwardAuthRole(rule.Role), Scope: &scope})
	}
	return body, nil
}

// GetForwardAuthSettings is GET /api/v1/auth/forward-auth.
func (app *App) GetForwardAuthSettings(ctx context.Context) (gen.ForwardAuthSettings, error) {
	row, err := app.store.Catalog.ForwardAuthSettings.Get(ctx, forwardAuthSettingsID)
	if err != nil && !ent.IsNotFound(err) {
		return gen.ForwardAuthSettings{}, err
	}
	return app.forwardAuthBody(ctx, app.store.Catalog, row)
}

// forwardRoles are the roles forward-auth may assign (IAM-048).
var forwardRoles = map[gen.ForwardAuthRole]bool{"manager": true, "member": true, "requester": true, "viewer": true}

// reservedHeaders carry other credentials or hop-by-hop data and cannot be
// trusted headers.
var reservedHeaders = map[string]bool{"Authorization": true, "Cookie": true, "X-Api-Key": true, "Host": true,
	"Origin": true, "Content-Type": true, "Content-Length": true, "X-Forwarded-For": true}

// ReplaceForwardAuthSettings is Owner-only (IAM-045).
func (app *App) ReplaceForwardAuthSettings(ctx context.Context, input gen.ForwardAuthSettingsInput) (gen.ForwardAuthSettings, error) {
	invalid := func(detail string) error { return problem(422, "validation_failed", detail) }
	headers := []*string{input.UserHeader, input.GroupsHeader, input.EmailHeader, input.NameHeader}
	defaults := []string{"Remote-User", "Remote-Groups", "Remote-Email", "Remote-Name"}
	values := make([]string, len(headers))
	for i, header := range headers {
		values[i] = defaults[i]
		if header != nil {
			values[i] = http.CanonicalHeaderKey(strings.TrimSpace(*header))
		}
		if reservedHeaders[values[i]] {
			return gen.ForwardAuthSettings{}, invalid(values[i] + " cannot be a forward-auth header.")
		}
	}
	if values[0] == "" {
		return gen.ForwardAuthSettings{}, invalid("Name the user header.")
	}
	if input.Enabled && len(app.forward.proxies) == 0 {
		return gen.ForwardAuthSettings{}, invalid("Set TRUSTED_PROXIES to the reverse proxy's address before enabling forward-auth.")
	}
	var result gen.ForwardAuthSettings
	err := app.oidcChange(ctx, func(tx *store.Tx, log *identityservice.AuditSink, actor *ent.User) error {
		var defaultScope schema.AssignmentScope
		if input.DefaultRole != nil {
			if !forwardRoles[*input.DefaultRole] {
				return invalid("Forward-auth cannot assign Owner or Admin.")
			}
			scope, err := validScope(ctx, tx.Catalog, user.Role(*input.DefaultRole), input.DefaultScope)
			if err != nil {
				return err
			}
			defaultScope = scope
		}
		var rules []oidcRuleInput
		if input.GroupRules != nil {
			for _, rule := range *input.GroupRules {
				if rule.ClaimValue == "" || len(rule.ClaimValue) > 256 {
					return invalid("Each group rule needs a group of 1 to 256 bytes.")
				}
				if !forwardRoles[rule.Role] {
					return invalid("Forward-auth group rules cannot assign Owner or Admin.")
				}
				scope, err := validScope(ctx, tx.Catalog, user.Role(rule.Role), rule.Scope)
				if err != nil {
					return err
				}
				rules = append(rules, oidcRuleInput{claimValue: rule.ClaimValue, role: groupmappingrule.Role(rule.Role), scope: scope})
			}
		}
		before, err := tx.Catalog.ForwardAuthSettings.Get(ctx, forwardAuthSettingsID)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		var row *ent.ForwardAuthSettings
		if before == nil {
			create := tx.Catalog.ForwardAuthSettings.Create().SetID(forwardAuthSettingsID).SetEnabled(input.Enabled).
				SetUserHeader(values[0]).SetGroupsHeader(values[1]).SetEmailHeader(values[2]).SetNameHeader(values[3]).
				SetMatchByUsername(input.MatchByUsername != nil && *input.MatchByUsername).SetJit(input.Jit != nil && *input.Jit)
			if input.DefaultRole != nil {
				create.SetDefaultRole(forwardauthsettings.DefaultRole(*input.DefaultRole)).SetDefaultScope(defaultScope)
			}
			row, err = create.Save(ctx)
		} else {
			update := tx.Catalog.ForwardAuthSettings.UpdateOne(before).SetEnabled(input.Enabled).
				SetUserHeader(values[0]).SetGroupsHeader(values[1]).SetEmailHeader(values[2]).SetNameHeader(values[3]).
				SetMatchByUsername(input.MatchByUsername != nil && *input.MatchByUsername).SetJit(input.Jit != nil && *input.Jit).
				AddVersion(1)
			if input.DefaultRole != nil {
				update.SetDefaultRole(forwardauthsettings.DefaultRole(*input.DefaultRole)).SetDefaultScope(defaultScope)
			} else {
				update.ClearDefaultRole().ClearDefaultScope()
			}
			row, err = update.Save(ctx)
		}
		if err != nil {
			return err
		}
		if _, err := tx.Catalog.GroupMappingRule.Delete().Where(groupmappingrule.ProviderEQ(groupmappingrule.ProviderForwardAuth)).Exec(ctx); err != nil {
			return err
		}
		for i, rule := range rules {
			id, err := uuid.NewV7()
			if err != nil {
				return err
			}
			if err := tx.Catalog.GroupMappingRule.Create().SetID(id.String()).SetProvider(groupmappingrule.ProviderForwardAuth).
				SetPosition(i).SetClaimValue(rule.claimValue).SetRole(rule.role).SetScope(rule.scope).Exec(ctx); err != nil {
				return err
			}
		}
		diff := map[string]any{"after": forwardAudit(row, len(rules))}
		if before != nil {
			diff["before"] = forwardAudit(before, -1)
		}
		if err := log.Record(identityservice.AuditRecord{Action: "auth_settings.forward_auth_changed", TargetType: "settings",
			TargetID: forwardAuthSettingsID, Outcome: auditevent.OutcomeOk, Diff: diff}); err != nil {
			return err
		}
		log.AfterCommit(func() {
			_ = app.reloadForwardAuth(context.Background())
			app.forward.mu.Lock()
			app.forward.resolved = nil
			app.forward.mu.Unlock()
		})
		result, err = app.forwardAuthBody(ctx, tx.Catalog, row)
		return err
	})
	return result, err
}

func forwardAudit(row *ent.ForwardAuthSettings, rules int) map[string]any {
	out := map[string]any{"enabled": row.Enabled, "userHeader": row.UserHeader, "groupsHeader": row.GroupsHeader,
		"matchByUsername": row.MatchByUsername, "jit": row.Jit, "defaultRole": row.DefaultRole}
	if rules >= 0 {
		out["groupRules"] = rules
	}
	return out
}
