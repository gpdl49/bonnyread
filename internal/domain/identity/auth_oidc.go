package identity

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/identity/oidc"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/groupmappingrule"
	entidentity "github.com/gpdl49/bonnyread/internal/platform/store/ent/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/identitysettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/librarygroup"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/oidcprovider"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
	"github.com/gpdl49/bonnyread/internal/platform/store/schema"
)

// oidcStateLifetime bounds a sign-in between start and callback (IAM-031).
const oidcStateLifetime = 10 * time.Minute

var defaultOIDCScopes = []string{"openid", "profile", "email"}

var slugPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)

// oidcRegistry keeps discovery state, backoff and the JWKS cache between
// sign-ins while the provider and egress revisions are current.
type oidcRegistry struct {
	mu        sync.Mutex
	providers map[string]oidcEntry
	// bootstrapGroup is BONNYREAD_BOOTSTRAP_OWNER_OIDC_GROUP (API-101).
	bootstrapGroup string
	// client replaces the HTTP client of every provider (tests).
	client *http.Client
}

type oidcEntry struct {
	version  int
	egress   string
	provider *oidc.Provider
}

func (app *Federation) oidcRedirectURL(slug string) string {
	return app.localHTTPURL + "/api/v1/auth/oidc/" + slug + "/callback"
}

func oidcConfig(row *ent.OIDCProvider, redirect string) oidc.Config {
	metrics.Secrets.Add(row.ClientSecret)
	return oidc.Config{Issuer: row.Issuer, ClientID: row.ClientID, ClientSecret: row.ClientSecret,
		Scopes: row.Scopes, RedirectURL: redirect, CACertificates: row.CaCertificates}
}

func (app *Federation) oidcClient(ctx context.Context, catalog *ent.Client, row *ent.OIDCProvider) (*oidc.Provider, error) {
	proxy, egress, err := settings.Proxy(ctx, catalog, settings.SignIn(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: egress unavailable", oidc.ErrUnavailable)
	}
	app.oidc.mu.Lock()
	defer app.oidc.mu.Unlock()
	if entry, ok := app.oidc.providers[row.ID]; ok && entry.version == row.Version && entry.egress == egress {
		return entry.provider, nil
	}
	config := oidcConfig(row, app.oidcRedirectURL(row.Slug))
	config.Proxy = proxy
	provider, err := oidc.New(config, app.credentials.Clock())
	if err != nil {
		return nil, err
	}
	if app.oidc.client != nil {
		provider.WithHTTPClient(app.oidc.client)
	}
	if app.oidc.providers == nil {
		app.oidc.providers = map[string]oidcEntry{}
	}
	if old, ok := app.oidc.providers[row.ID]; ok {
		old.provider.CloseIdleConnections()
	}
	app.oidc.providers[row.ID] = oidcEntry{version: row.Version, egress: egress, provider: provider}
	return provider, nil
}

func (app *Federation) forgetOIDCClient(id string) {
	app.oidc.mu.Lock()
	defer app.oidc.mu.Unlock()
	if old, ok := app.oidc.providers[id]; ok {
		old.provider.CloseIdleConnections()
		delete(app.oidc.providers, id)
	}
}

// OIDCProviders lists the providers for the sign-in page (GET /meta).
func (app *Federation) OIDCProviders(ctx context.Context) ([]OIDCSummary, error) {
	rows, err := app.store.Catalog.OIDCProvider.Query().Order(ent.Asc(oidcprovider.FieldDisplayName), ent.Asc(oidcprovider.FieldSlug)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]OIDCSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, OIDCSummary{Slug: row.Slug, DisplayName: row.DisplayName})
	}
	return out, nil
}

// oidcLogin is the signed content of the state cookie (IAM-031).
type oidcLogin struct {
	Provider string `json:"p"`
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Expires  int64  `json:"e"`
	// A native sign-in's redirect URI and S256 code challenge (API-102).
	Redirect  string `json:"r,omitempty"`
	Challenge string `json:"c,omitempty"`
}

// OIDCStateKey returns the catalog-wide HMAC key for state cookies, creating
// it on first use. Every node signs and verifies with the same key, so a
// callback may land on another node than the start.
func (app *Federation) oidcStateKey(ctx context.Context) ([]byte, error) {
	for range 2 {
		row, err := app.store.Catalog.IdentitySettings.Get(ctx, SettingsID)
		if err != nil && !ent.IsNotFound(err) {
			return nil, err
		}
		if row != nil && len(row.OidcStateKey) == 32 {
			return row.OidcStateKey, nil
		}
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if row == nil {
			err = app.store.Catalog.IdentitySettings.Create().SetID(SettingsID).SetOidcStateKey(key).Exec(ctx)
		} else {
			err = app.store.Catalog.IdentitySettings.Update().
				Where(identitysettings.IDEQ(SettingsID), identitysettings.OidcStateKeyIsNil()).
				SetOidcStateKey(key).Exec(ctx)
		}
		if err != nil && !ent.IsConstraintError(err) {
			return nil, err
		}
		// Another node may have won the race: read the stored key.
	}
	return nil, errors.New("could not create the OIDC state key")
}

func signOIDCLogin(key []byte, login oidcLogin) (string, error) {
	payload, err := json.Marshal(login)
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	return body + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func openOIDCLogin(key []byte, value string, now time.Time) (oidcLogin, bool) {
	body, sig, ok := strings.Cut(value, ".")
	if !ok {
		return oidcLogin{}, false
	}
	want, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return oidcLogin{}, false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	if !hmac.Equal(want, mac.Sum(nil)) {
		return oidcLogin{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return oidcLogin{}, false
	}
	var login oidcLogin
	if json.Unmarshal(payload, &login) != nil || login.State == "" || login.Nonce == "" || login.Verifier == "" ||
		!now.Before(time.Unix(login.Expires, 0)) {
		return oidcLogin{}, false
	}
	return login, true
}

func (app *Federation) OIDCProviderBySlug(ctx context.Context, slug string) (*ent.OIDCProvider, error) {
	row, err := app.store.Catalog.OIDCProvider.Query().Where(oidcprovider.SlugEQ(slug)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, problem(404, "not_found", "Unknown sign-in provider.")
	}
	return row, err
}

// StartOIDC begins a sign-in (F2 step 1).
func (app *Federation) StartOIDC(ctx context.Context, slug string) (OIDCStart, error) {
	return app.startOIDC(ctx, slug, "", "")
}

func (app *Federation) startOIDC(ctx context.Context, slug, redirect, challenge string) (OIDCStart, error) {
	ctx, cancel := app.callContext(ctx)
	defer cancel()
	row, err := app.OIDCProviderBySlug(ctx, slug)
	if err != nil {
		return OIDCStart{}, err
	}
	provider, err := app.oidcClient(ctx, app.store.Catalog, row)
	if err != nil {
		return OIDCStart{}, err
	}
	var login oidc.PKCE
	for _, field := range []*string{&login.State, &login.Nonce, &login.Verifier} {
		if *field, err = RandomToken(); err != nil {
			return OIDCStart{}, err
		}
	}
	target, err := provider.AuthorizationURL(ctx, login)
	if errors.Is(err, oidc.ErrUnavailable) {
		return OIDCStart{}, problem(503, "provider_unavailable", "The sign-in provider is unavailable. Try again later or use another sign-in method.")
	}
	if err != nil {
		return OIDCStart{}, err
	}
	key, err := app.oidcStateKey(ctx)
	if err != nil {
		return OIDCStart{}, err
	}
	expires := app.now().Add(oidcStateLifetime)
	cookie, err := signOIDCLogin(key, oidcLogin{Provider: row.ID, State: login.State, Nonce: login.Nonce,
		Verifier: login.Verifier, Expires: expires.Unix(), Redirect: redirect, Challenge: challenge})
	if err != nil {
		return OIDCStart{}, err
	}
	return OIDCStart{URL: target, Cookie: cookie, Expires: expires}, nil
}

// oidcOutcome is the result of the callback transaction.
type oidcOutcome struct {
	session LoginSession
	user    *ent.User
	denial  string // problem code when the login is refused
}

// CompleteOIDC finishes a sign-in (F2 steps 2–6). Refusals are audited as
// `auth.login` denied and count against the IP's sign-in limiter (IAM-058).
func (app *Federation) CompleteOIDC(ctx context.Context, slug, cookie string, params OIDCCallback) (LoginSession, error) {
	ctx, cancel := app.callContext(ctx)
	defer cancel()
	ip := app.metadata(ctx).IP
	retry, err := ThrottleRetry(ctx, app.store.Catalog, IpThrottleKeys(ip), app.now().UTC())
	if err != nil {
		return LoginSession{}, err
	}
	if retry > 0 {
		return LoginSession{}, Throttled(retry)
	}
	row, err := app.OIDCProviderBySlug(ctx, slug)
	if err != nil {
		return LoginSession{}, err
	}
	key, err := app.oidcStateKey(ctx)
	if err != nil {
		return LoginSession{}, err
	}
	login, ok := openOIDCLogin(key, cookie, app.now())
	state := ""
	if params.State != nil {
		state = *params.State
	}
	if !ok || login.Provider != row.ID || !hmac.Equal([]byte(state), []byte(login.State)) {
		return LoginSession{}, app.oidcDenied(ctx, row, nil, "invalid_credentials", "state")
	}
	if params.Error != nil {
		// The provider refused or the user cancelled; its description is not
		// shown or stored.
		return LoginSession{}, app.oidcDenied(ctx, row, nil, "invalid_credentials", "provider_error")
	}
	if params.Code == nil || *params.Code == "" {
		return LoginSession{}, app.oidcDenied(ctx, row, nil, "invalid_credentials", "code")
	}
	provider, err := app.oidcClient(ctx, app.store.Catalog, row)
	if err != nil {
		return LoginSession{}, err
	}
	claimMap := row.ClaimMap
	var required []string
	for _, path := range []string{claimMap.Username, claimMap.DisplayName, claimMap.Groups} {
		if path != "" {
			required = append(required, path)
		}
	}
	claims, err := provider.Exchange(ctx, *params.Code, oidc.PKCE{State: login.State, Nonce: login.Nonce, Verifier: login.Verifier}, required)
	if errors.Is(err, oidc.ErrUnavailable) {
		return LoginSession{}, problem(503, "provider_unavailable", "The sign-in provider is unavailable.")
	}
	if err != nil {
		slog.WarnContext(ctx, "OIDC code exchange failed", "provider", row.Slug, "error", err)
		return LoginSession{}, app.oidcDenied(ctx, row, nil, "invalid_credentials", "token")
	}
	var outcome oidcOutcome
	err = app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
		var err error
		outcome, err = app.oidcSignIn(ctx, tx, log, row, claims)
		return err
	})
	var denied *oidcDenial
	if errors.As(err, &denied) {
		return LoginSession{}, app.oidcDenied(ctx, row, denied.user, denied.code, denied.code)
	}
	if err != nil {
		return LoginSession{}, err
	}
	if outcome.denial != "" {
		return LoginSession{}, app.oidcDenied(ctx, row, outcome.user, outcome.denial, outcome.denial)
	}
	return outcome.session, nil
}

// oidcDenial rolls the callback transaction back and refuses the login.
type oidcDenial struct {
	code string
	user *ent.User
}

func (e *oidcDenial) Error() string { return e.code }

var oidcDenialDetail = map[string]string{
	"invalid_credentials": "The sign-in could not be completed. Try again.",
	"not_provisioned":     "This account is not set up on this server.",
	"no_role":             "This account has no role on this server.",
	"disabled":            "This account is disabled.",
}

// oidcDenied records a refused login and returns its problem. Failed state
// or token checks count against the IP's limiter; policy refusals do not,
// since they are not guesses.
func (app *Federation) oidcDenied(ctx context.Context, row *ent.OIDCProvider, u *ent.User, code, reason string) error {
	ip := app.metadata(ctx).IP
	err := app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
		if code == "invalid_credentials" {
			if err := ThrottleFail(ctx, tx.Catalog, IpThrottleKeys(ip), 1, app.now().UTC()); err != nil {
				return err
			}
		}
		record := AuditRecord{TargetType: "user"}
		if u != nil {
			record = UserTarget(u)
		}
		record.Action, record.Outcome = "auth.login", auditevent.OutcomeDenied
		record.Diff = map[string]any{"method": "oidc", "provider": row.Slug, "reason": reason}
		return log.Record(record)
	})
	if err != nil {
		return err
	}
	status := 403
	if code == "invalid_credentials" {
		status = 401
	}
	return problem(status, code, oidcDenialDetail[code])
}

func oidcIdentityProvider(row *ent.OIDCProvider) string {
	return "oidc:" + strings.TrimRight(row.Issuer, "/")
}

// oidcSignIn resolves or provisions the user, syncs its group assignments
// and starts a session, inside one transaction.
func (app *Federation) oidcSignIn(ctx context.Context, tx *store.Tx, log *AuditSink, row *ent.OIDCProvider, claims oidc.Claims) (oidcOutcome, error) {
	client := tx.Catalog
	subject := claims.Subject()
	claimMap := row.ClaimMap
	username := oidc.String(claims, claimMap.Username)
	groups := []string{}
	if claimMap.Groups != "" {
		groups = oidc.Strings(claims, claimMap.Groups)
	}
	ident, err := client.Identity.Query().Where(entidentity.ProviderEQ(oidcIdentityProvider(row)), entidentity.SubjectEQ(subject)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return oidcOutcome{}, err
	}
	hasOwner, err := ownerExists(ctx, client)
	if err != nil {
		return oidcOutcome{}, err
	}
	var u *ent.User
	created := false
	switch {
	case ident != nil:
		if ident.Disabled {
			return oidcOutcome{}, &oidcDenial{code: "disabled"}
		}
		if u, err = client.User.Get(ctx, ident.UserID); err != nil {
			return oidcOutcome{}, err
		}
	case !hasOwner:
		// Before the first Owner exists, only a member of
		// BONNYREAD_BOOTSTRAP_OWNER_OIDC_GROUP may sign in, and becomes Owner (API-101).
		if app.oidc.bootstrapGroup == "" || !slices.Contains(groups, app.oidc.bootstrapGroup) {
			return oidcOutcome{}, &oidcDenial{code: "not_provisioned"}
		}
		if u, err = createOIDCUser(ctx, client, log, row, username, subject, user.RoleOwner); err != nil {
			return oidcOutcome{}, err
		}
		if _, err := CreateAssignment(ctx, log, u, DefaultAssignment(user.RoleOwner), "", true); err != nil {
			return oidcOutcome{}, err
		}
		created = true
	case row.Jit:
		if u, err = createOIDCUser(ctx, client, log, row, username, subject, user.RoleViewer); err != nil {
			return oidcOutcome{}, err
		}
		created = true
	default:
		// JIT off: a user pre-created by an admin with the same username
		// (IAM-037). Owners are never linked this way, as with link by
		// e-mail (IAM-012).
		if username == "" {
			return oidcOutcome{}, &oidcDenial{code: "not_provisioned"}
		}
		u, err = client.User.Query().Where(user.UsernameFoldedEQ(FoldUsername(username)), user.KindEQ(user.KindHuman)).Only(ctx)
		if ent.IsNotFound(err) {
			return oidcOutcome{}, &oidcDenial{code: "not_provisioned"}
		}
		if err != nil {
			return oidcOutcome{}, err
		}
		if u.Role == user.RoleOwner {
			return oidcOutcome{}, &oidcDenial{code: "not_provisioned", user: u}
		}
		linked, err := client.Identity.Query().Where(entidentity.UserIDEQ(u.ID), entidentity.OidcProviderIDEQ(row.ID)).Exist(ctx)
		if err != nil {
			return oidcOutcome{}, err
		}
		if linked {
			// The user already holds another subject at this provider.
			return oidcOutcome{}, &oidcDenial{code: "not_provisioned", user: u}
		}
	}
	if u.Disabled || u.Kind != user.KindHuman {
		return oidcOutcome{}, &oidcDenial{code: "disabled", user: u}
	}
	now := app.now().UTC()
	if ident == nil {
		id, err := uuid.NewV7()
		if err != nil {
			return oidcOutcome{}, err
		}
		ident, err = client.Identity.Create().SetID(id.String()).SetUserID(u.ID).SetProvider(oidcIdentityProvider(row)).
			SetSubject(subject).SetOidcProviderID(row.ID).SetClaims(oidcClaimSnapshot(claims, claimMap)).
			SetCreatedAt(now).SetLastVerifiedAt(now).Save(ctx)
		if err != nil {
			return oidcOutcome{}, err
		}
		record := UserTarget(u)
		record.Action, record.Outcome = "identity.linked", auditevent.OutcomeOk
		record.Diff = map[string]any{"provider": "oidc", "oidcProvider": row.Slug}
		if err := log.Record(record); err != nil {
			return oidcOutcome{}, err
		}
	} else if err := client.Identity.UpdateOne(ident).SetClaims(oidcClaimSnapshot(claims, claimMap)).SetLastVerifiedAt(now).Exec(ctx); err != nil {
		return oidcOutcome{}, err
	}
	var defaultRole *user.Role
	if row.DefaultRole != nil {
		defaultRole = new(user.Role(*row.DefaultRole))
	}
	changed, err := syncGroupRules(ctx, client, log, u, groupSync{rules: groupmappingrule.ProviderOidc, providerID: row.ID,
		source: roleassignment.SourceOidcGroup, defaultRole: defaultRole, defaultScope: row.DefaultScope, label: row.Slug, system: "oidc"}, groups)
	if err != nil {
		return oidcOutcome{}, err
	}
	if changed || created {
		if u, err = app.credentials.ChangedPrincipal(ctx, log, u); err != nil {
			return oidcOutcome{}, err
		}
	}
	count, err := client.RoleAssignment.Query().Where(roleassignment.UserIDEQ(u.ID)).Count(ctx)
	if err != nil {
		return oidcOutcome{}, err
	}
	if count == 0 {
		if created {
			return oidcOutcome{}, &oidcDenial{code: "no_role"}
		}
		// Keep the removals of an existing user and refuse the login (IAM-035).
		return oidcOutcome{user: u, denial: "no_role"}, nil
	}
	// The session records its identity so logout can end the provider
	// session too (IAM-038).
	session, err := StartIdentitySession(ctx, client, log, u, ident.ID, map[string]any{"method": "oidc"})
	if err != nil {
		return oidcOutcome{}, err
	}
	if app.credentials.totpRequired(u) {
		session.Step = LoginStepEnrolTOTP
	}
	return oidcOutcome{session: session, user: u}, nil
}

// oidcClaimSnapshot keeps the mapped claims of the last login for display;
// the raw token is not stored.
func oidcClaimSnapshot(claims oidc.Claims, claimMap schema.OIDCClaimMap) map[string]any {
	out := map[string]any{"sub": claims.Subject()}
	for name, path := range map[string]string{"username": claimMap.Username, "displayName": claimMap.DisplayName,
		"email": claimMap.Email, "emailVerified": claimMap.EmailVerified, "groups": claimMap.Groups} {
		if path == "" {
			continue
		}
		if value, ok := oidc.Lookup(claims, path); ok {
			out[name] = value
		}
	}
	return out
}

// createOIDCUser provisions a human user without a password (IAM-037). A
// taken or invalid username gets a numeric suffix or a name derived from the
// subject; it never links to the existing user (IAM-011).
func createOIDCUser(ctx context.Context, client *ent.Client, log *AuditSink, row *ent.OIDCProvider, username, subject string, role user.Role) (*ent.User, error) {
	return provisionUser(ctx, client, log, provisioning{username: username, fallbackPrefix: row.Slug,
		fallbackSeed: row.ID + "\x00" + subject, createdBy: "oidc:" + row.Slug, system: "oidc", label: row.Slug}, role)
}

// provisioning describes a just-in-time user.
type provisioning struct {
	username       string
	fallbackPrefix string // used with a hash of fallbackSeed when username is invalid
	fallbackSeed   string
	createdBy      string
	system         string
	label          string
}

func provisionUser(ctx context.Context, client *ent.Client, log *AuditSink, p provisioning, role user.Role) (*ent.User, error) {
	base := strings.TrimSpace(p.username)
	if ValidUsername(base) != nil {
		sum := sha256.Sum256([]byte(p.fallbackSeed))
		base = p.fallbackPrefix + "-" + hex.EncodeToString(sum[:4])
	}
	name := ""
	for i := 1; i <= 100; i++ {
		candidate := base
		if i > 1 {
			suffix := "-" + strconv.Itoa(i)
			candidate = truncateRunes(base, 64-len(suffix)) + suffix
		}
		taken, err := client.User.Query().Where(user.UsernameFoldedEQ(FoldUsername(candidate))).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if !taken {
			name = candidate
			break
		}
	}
	if name == "" {
		return nil, &oidcDenial{code: "not_provisioned"}
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	u, err := client.User.Create().SetID(id.String()).SetKind(user.KindHuman).SetUsername(name).
		SetUsernameFolded(FoldUsername(name)).SetRole(role).SetCreatedBy(p.createdBy).Save(ctx)
	if err != nil {
		return nil, err
	}
	record := UserTarget(u)
	record.Action, record.Outcome, record.System = "user.created", auditevent.OutcomeOk, p.system
	record.Diff = map[string]any{"after": map[string]any{"kind": "human"}, "provider": p.label}
	return u, log.Record(record)
}

func truncateRunes(value string, n int) string {
	runes := []rune(value)
	if len(runes) > n {
		return string(runes[:n])
	}
	return value
}

// groupSync names the rules and assignments one sign-in method syncs.
type groupSync struct {
	rules        groupmappingrule.Provider
	providerID   string // the OIDC provider; empty for forward-auth
	source       roleassignment.Source
	defaultRole  *user.Role
	defaultScope schema.AssignmentScope
	label        string // audited as "provider"
	system       string // audited actor
}

// syncGroupRules recomputes the user's group assignments for one provider
// (IAM-034, IAM-035, IAM-047): assignments of rules that match are kept or
// added, others are removed; manual assignments are never touched. When no
// rule matches and the user holds no manual assignment, the default role
// applies. It reports whether anything changed.
func syncGroupRules(ctx context.Context, client *ent.Client, log *AuditSink, u *ent.User, sync groupSync, groups []string) (bool, error) {
	ruleQuery := client.GroupMappingRule.Query().Where(groupmappingrule.ProviderEQ(sync.rules))
	if sync.providerID != "" {
		ruleQuery.Where(groupmappingrule.OidcProviderIDEQ(sync.providerID))
	}
	rules, err := ruleQuery.Order(ent.Asc(groupmappingrule.FieldPosition)).All(ctx)
	if err != nil {
		return false, err
	}
	var want []AssignmentSpec
	for _, rule := range rules {
		if slices.Contains(groups, rule.ClaimValue) {
			spec := scopeSpec(user.Role(rule.Role), rule.Scope)
			spec.RuleID = rule.ID
			want = append(want, spec)
		}
	}
	if len(want) == 0 && sync.defaultRole != nil {
		manual, err := client.RoleAssignment.Query().Where(roleassignment.UserIDEQ(u.ID),
			roleassignment.SourceEQ(roleassignment.SourceManual)).Exist(ctx)
		if err != nil {
			return false, err
		}
		if !manual {
			want = append(want, scopeSpec(*sync.defaultRole, sync.defaultScope))
		}
	}
	for i := range want {
		want[i].Source, want[i].ProviderID = sync.source, sync.providerID
	}
	existingQuery := client.RoleAssignment.Query().Where(roleassignment.UserIDEQ(u.ID), roleassignment.SourceEQ(sync.source))
	if sync.providerID != "" {
		existingQuery.Where(roleassignment.SourceProviderIDEQ(sync.providerID))
	}
	existing, err := existingQuery.Order(ent.Asc(roleassignment.FieldID)).All(ctx)
	if err != nil {
		return false, err
	}
	changed := false
	kept := make([]bool, len(want))
	for _, current := range existing {
		match := slices.IndexFunc(want, func(spec AssignmentSpec) bool {
			return spec.RuleID == current.SourceRuleID && spec.Matches(current)
		})
		if match >= 0 && !kept[match] {
			kept[match] = true
			continue
		}
		if err := client.RoleAssignment.DeleteOne(current).Exec(ctx); err != nil {
			return false, err
		}
		record := UserTarget(u)
		record.Action, record.Outcome, record.System = "role.unassigned", auditevent.OutcomeOk, sync.system
		record.Diff = map[string]any{"before": AssignmentDiff(current), "source": string(current.Source), "provider": sync.label}
		if err := log.Record(record); err != nil {
			return false, err
		}
		changed = true
	}
	for i, spec := range want {
		if kept[i] {
			continue
		}
		if _, err := CreateAssignment(ctx, log, u, spec, "", true); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

func scopeSpec(role user.Role, scope schema.AssignmentScope) AssignmentSpec {
	spec := AssignmentSpec{Role: role, Kinds: SortedSet(scope.Kinds), Groups: SortedSet(scope.LibraryGroups)}
	if len(spec.Kinds) == 0 {
		spec.Kinds = nil
	}
	if len(spec.Groups) == 0 {
		spec.Groups = nil
	}
	if scope.Ownership != "" {
		ownership := roleassignment.Ownership(scope.Ownership)
		spec.Ownership = &ownership
	}
	return spec
}

// ListOIDCProviders is GET /api/v1/auth/oidc-providers.
func (app *Federation) ListOIDCProviders(ctx context.Context) (OIDCProviders, error) {
	rows, err := app.store.Catalog.OIDCProvider.Query().Order(ent.Asc(oidcprovider.FieldSlug)).All(ctx)
	if err != nil {
		return OIDCProviders{}, err
	}
	out := OIDCProviders{Items: make([]OIDCProvider, 0, len(rows))}
	for _, row := range rows {
		body, err := app.oidcProviderBody(ctx, app.store.Catalog, row)
		if err != nil {
			return OIDCProviders{}, err
		}
		out.Items = append(out.Items, body)
	}
	return out, nil
}

func (app *Federation) oidcProviderBody(ctx context.Context, client *ent.Client, row *ent.OIDCProvider) (OIDCProvider, error) {
	rules, err := client.GroupMappingRule.Query().Where(groupmappingrule.ProviderEQ(groupmappingrule.ProviderOidc),
		groupmappingrule.OidcProviderIDEQ(row.ID)).Order(ent.Asc(groupmappingrule.FieldPosition)).All(ctx)
	if err != nil {
		return OIDCProvider{}, err
	}
	id, _ := uuid.Parse(row.ID)
	claims := row.ClaimMap
	body := OIDCProvider{
		Id: uuid.UUID(id), Slug: row.Slug, DisplayName: row.DisplayName, Issuer: row.Issuer, ClientId: row.ClientID,
		HasClientSecret: row.ClientSecret != "", Scopes: NonNil(row.Scopes), Jit: row.Jit,
		Claims: OIDCClaimMap{Username: &claims.Username, DisplayName: &claims.DisplayName, Email: &claims.Email,
			EmailVerified: &claims.EmailVerified, Groups: &claims.Groups},
		RedirectUri: app.oidcRedirectURL(row.Slug), GroupRules: make([]GroupRule, 0, len(rules)),
	}
	if row.CaCertificates != "" {
		body.CaCertificates = &row.CaCertificates
	}
	if row.DefaultRole != nil {
		role := AssignableRole(*row.DefaultRole)
		body.DefaultRole = &role
		scope := scopeBody(row.DefaultScope)
		body.DefaultScope = &scope
	}
	for _, rule := range rules {
		scope := scopeBody(rule.Scope)
		body.GroupRules = append(body.GroupRules, GroupRule{ClaimValue: rule.ClaimValue, Role: AssignableRole(rule.Role), Scope: &scope})
	}
	body.Healthy = true
	if provider, err := app.oidcClient(ctx, client, row); err != nil {
		body.Healthy, body.HealthDetail = false, new(err.Error())
	} else if err := provider.Health(); err != nil && !errors.Is(err, oidc.ErrUnavailable) {
		// ErrUnavailable alone means discovery has not run yet.
		body.Healthy, body.HealthDetail = false, new(err.Error())
	}
	return body, nil
}

func scopeBody(scope schema.AssignmentScope) AssignmentScope {
	kinds := make([]ScopeKind, 0, len(scope.Kinds))
	for _, kind := range scope.Kinds {
		kinds = append(kinds, ScopeKind(kind))
	}
	groups := make([]uuid.UUID, 0, len(scope.LibraryGroups))
	for _, group := range scope.LibraryGroups {
		if id, err := uuid.Parse(group); err == nil {
			groups = append(groups, uuid.UUID(id))
		}
	}
	body := AssignmentScope{Kinds: &kinds, LibraryGroupIds: &groups}
	if scope.Ownership != "" {
		ownership := AssignmentScopeOwnership(scope.Ownership)
		body.Ownership = &ownership
	}
	return body
}

// oidcInput is a validated provider input.
type oidcInput struct {
	OIDCProviderInput
	claims       schema.OIDCClaimMap
	scopes       []string
	defaultScope schema.AssignmentScope
	rules        []oidcRuleInput
}

type oidcRuleInput struct {
	claimValue string
	role       groupmappingrule.Role
	scope      schema.AssignmentScope
}

func validateOIDCInput(ctx context.Context, client *ent.Client, input OIDCProviderInput) (oidcInput, error) {
	out := oidcInput{OIDCProviderInput: input}
	invalid := func(detail string) (oidcInput, error) { return oidcInput{}, problem(422, "validation_failed", detail) }
	if !slugPattern.MatchString(input.Slug) {
		return invalid("The slug is 1 to 64 lowercase letters, digits or hyphens.")
	}
	if strings.TrimSpace(input.DisplayName) == "" || len(input.DisplayName) > 128 {
		return invalid("Provide a display name of 1 to 128 bytes.")
	}
	if input.ClientId == "" || len(input.ClientId) > 512 || len(input.Issuer) > 512 {
		return invalid("Provide the issuer and client ID.")
	}
	ca := ""
	if input.CaCertificates != nil {
		ca = strings.TrimSpace(*input.CaCertificates)
	}
	if _, err := oidc.New(oidc.Config{Issuer: input.Issuer, ClientID: input.ClientId, CACertificates: ca}, nil); err != nil {
		return invalid(strings.TrimPrefix(err.Error(), "oidc: ") + ".")
	}
	out.claims = schema.OIDCClaimMap{Username: "preferred_username", DisplayName: "name", Email: "email", EmailVerified: "email_verified"}
	if c := input.Claims; c != nil {
		for _, pair := range []struct {
			in  *string
			out *string
		}{{c.Username, &out.claims.Username}, {c.DisplayName, &out.claims.DisplayName}, {c.Email, &out.claims.Email},
			{c.EmailVerified, &out.claims.EmailVerified}, {c.Groups, &out.claims.Groups}} {
			if pair.in != nil {
				*pair.out = strings.TrimSpace(*pair.in)
				if len(*pair.out) > 256 {
					return invalid("Claim paths are at most 256 bytes.")
				}
			}
		}
	}
	if out.claims.Username == "" {
		return invalid("Map the username claim.")
	}
	out.scopes = slices.Clone(defaultOIDCScopes)
	if input.Scopes != nil {
		out.scopes = nil
		for _, scope := range *input.Scopes {
			if scope == "" || len(scope) > 128 || strings.ContainsAny(scope, " \t\r\n\"\\") {
				return invalid("Scopes are single words.")
			}
			out.scopes = append(out.scopes, scope)
		}
	}
	if !slices.Contains(out.scopes, "openid") {
		out.scopes = append([]string{"openid"}, out.scopes...)
	}
	if input.Scopes == nil && out.claims.Groups != "" && !slices.Contains(out.scopes, "groups") {
		out.scopes = append(out.scopes, "groups")
	}
	out.scopes = slices.Compact(out.scopes)
	if input.DefaultRole != nil {
		scope, err := validScope(ctx, client, user.Role(*input.DefaultRole), input.DefaultScope)
		if err != nil {
			return oidcInput{}, err
		}
		out.defaultScope = scope
	}
	if input.GroupRules != nil {
		if len(*input.GroupRules) > 256 {
			return invalid("A provider has at most 256 group rules.")
		}
		for _, rule := range *input.GroupRules {
			if rule.ClaimValue == "" || len(rule.ClaimValue) > 256 {
				return invalid("Each group rule needs a claim value of 1 to 256 bytes.")
			}
			// AssignableRole excludes Owner and Service (IAM-036).
			if groupmappingrule.RoleValidator(groupmappingrule.Role(rule.Role)) != nil {
				return invalid("Group rules may not assign Owner or Service.")
			}
			scope, err := validScope(ctx, client, user.Role(rule.Role), rule.Scope)
			if err != nil {
				return oidcInput{}, err
			}
			out.rules = append(out.rules, oidcRuleInput{claimValue: rule.ClaimValue, role: groupmappingrule.Role(rule.Role), scope: scope})
		}
	}
	return out, nil
}

func validScope(ctx context.Context, client *ent.Client, role user.Role, scope *AssignmentScope) (schema.AssignmentScope, error) {
	if oidcprovider.DefaultRoleValidator(oidcprovider.DefaultRole(role)) != nil {
		return schema.AssignmentScope{}, problem(422, "validation_failed", "Choose a role other than Owner or Service.")
	}
	input := RoleAssignmentInput{Role: Role(role)}
	if scope != nil {
		input.Kinds, input.LibraryGroupIds = scope.Kinds, scope.LibraryGroupIds
		if scope.Ownership != nil {
			ownership := RoleAssignmentInputOwnership(*scope.Ownership)
			input.Ownership = &ownership
		}
	}
	spec, err := ValidateAssignment(input)
	if err != nil {
		return schema.AssignmentScope{}, err
	}
	if len(spec.Groups) > 0 {
		found, err := client.LibraryGroup.Query().Where(librarygroup.IDIn(spec.Groups...)).Count(ctx)
		if err != nil {
			return schema.AssignmentScope{}, err
		}
		if found != len(spec.Groups) {
			return schema.AssignmentScope{}, problem(422, "validation_failed", "Unknown library group.")
		}
	}
	out := schema.AssignmentScope{Kinds: spec.Kinds, LibraryGroups: spec.Groups}
	if spec.Ownership != nil {
		out.Ownership = string(*spec.Ownership)
	}
	return out, nil
}

// oidcAudit is the audited form of a provider; the client secret is shown
// only as present or absent (IAM-006).
func oidcAudit(row *ent.OIDCProvider, rules int) map[string]any {
	return map[string]any{"slug": row.Slug, "displayName": row.DisplayName, "issuer": row.Issuer, "clientId": row.ClientID,
		"clientSecret": map[bool]string{true: "set", false: "none"}[row.ClientSecret != ""], "scopes": row.Scopes,
		"jit": row.Jit, "defaultRole": row.DefaultRole, "groupRules": rules}
}

func (app *Federation) oidcChange(ctx context.Context, work func(*store.Tx, *AuditSink, *ent.User) error) error {
	return app.credentials.UserChange(ctx, "auth_settings:manage", func(tx *store.Tx, log *AuditSink, actor *ent.User) error {
		if actor.Role != user.RoleOwner {
			return &DeniedError{Detail: "Only an Owner may change sign-in providers."}
		}
		return work(tx, log, actor)
	})
}

func writeOIDCRules(ctx context.Context, client *ent.Client, providerID string, rules []oidcRuleInput) error {
	if _, err := client.GroupMappingRule.Delete().Where(groupmappingrule.ProviderEQ(groupmappingrule.ProviderOidc),
		groupmappingrule.OidcProviderIDEQ(providerID)).Exec(ctx); err != nil {
		return err
	}
	for i, rule := range rules {
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		if err := client.GroupMappingRule.Create().SetID(id.String()).SetProvider(groupmappingrule.ProviderOidc).
			SetOidcProviderID(providerID).SetPosition(i).SetClaimValue(rule.claimValue).SetRole(rule.role).
			SetScope(rule.scope).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

// CreateOIDCProvider is Owner-only (IAM-073).
func (app *Federation) CreateOIDCProvider(ctx context.Context, input OIDCProviderInput) (OIDCProvider, error) {
	var result OIDCProvider
	err := app.oidcChange(ctx, func(tx *store.Tx, log *AuditSink, actor *ent.User) error {
		valid, err := validateOIDCInput(ctx, tx.Catalog, input)
		if err != nil {
			return err
		}
		row, err := createOIDCProvider(ctx, tx.Catalog, valid, secretValue(input.ClientSecret))
		if err != nil {
			return err
		}
		if err := log.Record(AuditRecord{Action: "auth_settings.oidc_created", TargetType: "oidc_provider", TargetID: row.ID,
			TargetName: row.Slug, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"after": oidcAudit(row, len(valid.rules))}}); err != nil {
			return err
		}
		result, err = app.oidcProviderBody(ctx, tx.Catalog, row)
		return err
	})
	return result, err
}

func secretValue(secret SecretChange) string {
	if !secret.Specified {
		return ""
	}
	return deref(secret.Value)
}

func createOIDCProvider(ctx context.Context, client *ent.Client, valid oidcInput, secret string) (*ent.OIDCProvider, error) {
	taken, err := client.OIDCProvider.Query().Where(oidcprovider.SlugEQ(valid.Slug)).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if taken {
		return nil, problem(409, "conflict", "A provider with this slug already exists.")
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	create := client.OIDCProvider.Create().SetID(id.String()).SetSlug(valid.Slug).SetDisplayName(strings.TrimSpace(valid.DisplayName)).
		SetIssuer(valid.Issuer).SetClientID(valid.ClientId).SetScopes(valid.scopes).SetClaimMap(valid.claims).
		SetJit(valid.Jit == nil || *valid.Jit)
	if secret != "" {
		create.SetClientSecret(secret)
	}
	if valid.CaCertificates != nil && strings.TrimSpace(*valid.CaCertificates) != "" {
		create.SetCaCertificates(strings.TrimSpace(*valid.CaCertificates))
	}
	if valid.DefaultRole != nil {
		create.SetDefaultRole(oidcprovider.DefaultRole(*valid.DefaultRole)).SetDefaultScope(valid.defaultScope)
	}
	row, err := create.Save(ctx)
	if ent.IsConstraintError(err) {
		return nil, problem(409, "conflict", "A provider with this slug already exists.")
	}
	if err != nil {
		return nil, err
	}
	return row, writeOIDCRules(ctx, client, row.ID, valid.rules)
}

// ReplaceOIDCProvider is Owner-only. An omitted client secret keeps the
// stored one; null clears it.
func (app *Federation) ReplaceOIDCProvider(ctx context.Context, id string, input OIDCProviderInput) (OIDCProvider, error) {
	var result OIDCProvider
	err := app.oidcChange(ctx, func(tx *store.Tx, log *AuditSink, actor *ent.User) error {
		before, err := tx.Catalog.OIDCProvider.Get(ctx, id)
		if ent.IsNotFound(err) {
			return problem(404, "not_found", "Unknown sign-in provider.")
		}
		if err != nil {
			return err
		}
		valid, err := validateOIDCInput(ctx, tx.Catalog, input)
		if err != nil {
			return err
		}
		if valid.Slug != before.Slug {
			taken, err := tx.Catalog.OIDCProvider.Query().Where(oidcprovider.SlugEQ(valid.Slug)).Exist(ctx)
			if err != nil {
				return err
			}
			if taken {
				return problem(409, "conflict", "A provider with this slug already exists.")
			}
		}
		if strings.TrimRight(valid.Issuer, "/") != strings.TrimRight(before.Issuer, "/") {
			// Identities are keyed by issuer; moving them would let another
			// issuer's subjects take over these users.
			linked, err := tx.Catalog.Identity.Query().Where(entidentity.OidcProviderIDEQ(id)).Exist(ctx)
			if err != nil {
				return err
			}
			if linked {
				return problem(409, "conflict", "Users are linked to this issuer. Add a new provider for a different issuer.")
			}
		}
		rulesBefore, err := tx.Catalog.GroupMappingRule.Query().Where(groupmappingrule.OidcProviderIDEQ(id)).Count(ctx)
		if err != nil {
			return err
		}
		update := tx.Catalog.OIDCProvider.UpdateOne(before).SetSlug(valid.Slug).SetDisplayName(strings.TrimSpace(valid.DisplayName)).
			SetIssuer(valid.Issuer).SetClientID(valid.ClientId).SetScopes(valid.scopes).SetClaimMap(valid.claims).
			SetJit(valid.Jit == nil || *valid.Jit).AddVersion(1).SetUpdatedAt(time.Now().UTC())
		switch {
		case !input.ClientSecret.Specified:
		case input.ClientSecret.Value == nil:
			update.ClearClientSecret()
		default:
			update.SetClientSecret(secretValue(input.ClientSecret))
		}
		if valid.CaCertificates != nil && strings.TrimSpace(*valid.CaCertificates) != "" {
			update.SetCaCertificates(strings.TrimSpace(*valid.CaCertificates))
		} else {
			update.ClearCaCertificates()
		}
		if valid.DefaultRole != nil {
			update.SetDefaultRole(oidcprovider.DefaultRole(*valid.DefaultRole)).SetDefaultScope(valid.defaultScope)
		} else {
			update.ClearDefaultRole().ClearDefaultScope()
		}
		row, err := update.Save(ctx)
		if err != nil {
			return err
		}
		if err := writeOIDCRules(ctx, tx.Catalog, id, valid.rules); err != nil {
			return err
		}
		if err := log.Record(AuditRecord{Action: "auth_settings.oidc_changed", TargetType: "oidc_provider", TargetID: row.ID,
			TargetName: row.Slug, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"before": oidcAudit(before, rulesBefore), "after": oidcAudit(row, len(valid.rules))}}); err != nil {
			return err
		}
		log.AfterCommit(func() { app.forgetOIDCClient(id) })
		result, err = app.oidcProviderBody(ctx, tx.Catalog, row)
		return err
	})
	return result, err
}

// DeleteOIDCProvider removes the provider, its rules, its identities and the
// assignments its rules produced, bumping each affected user (IAM-016).
func (app *Federation) DeleteOIDCProvider(ctx context.Context, id string) error {
	return app.oidcChange(ctx, func(tx *store.Tx, log *AuditSink, actor *ent.User) error {
		row, err := tx.Catalog.OIDCProvider.Get(ctx, id)
		if ent.IsNotFound(err) {
			return problem(404, "not_found", "Unknown sign-in provider.")
		}
		if err != nil {
			return err
		}
		affected := map[string]bool{}
		idents, err := tx.Catalog.Identity.Query().Where(entidentity.OidcProviderIDEQ(id)).All(ctx)
		if err != nil {
			return err
		}
		for _, ident := range idents {
			affected[ident.UserID] = true
		}
		assignments, err := tx.Catalog.RoleAssignment.Query().Where(roleassignment.SourceEQ(roleassignment.SourceOidcGroup),
			roleassignment.SourceProviderIDEQ(id)).All(ctx)
		if err != nil {
			return err
		}
		for _, assignment := range assignments {
			affected[assignment.UserID] = true
		}
		if _, err := tx.Catalog.RoleAssignment.Delete().Where(roleassignment.SourceEQ(roleassignment.SourceOidcGroup),
			roleassignment.SourceProviderIDEQ(id)).Exec(ctx); err != nil {
			return err
		}
		if _, err := tx.Catalog.Identity.Delete().Where(entidentity.OidcProviderIDEQ(id)).Exec(ctx); err != nil {
			return err
		}
		if _, err := tx.Catalog.GroupMappingRule.Delete().Where(groupmappingrule.OidcProviderIDEQ(id)).Exec(ctx); err != nil {
			return err
		}
		if err := tx.Catalog.OIDCProvider.DeleteOne(row).Exec(ctx); err != nil {
			return err
		}
		users := make([]string, 0, len(affected))
		for userID := range affected {
			users = append(users, userID)
		}
		slices.Sort(users)
		for _, userID := range users {
			u, err := tx.Catalog.User.Get(ctx, userID)
			if err != nil {
				return err
			}
			for _, assignment := range assignments {
				if assignment.UserID != userID {
					continue
				}
				record := UserTarget(u)
				record.Action, record.Outcome = "role.unassigned", auditevent.OutcomeOk
				record.Diff = map[string]any{"before": AssignmentDiff(assignment), "source": string(assignment.Source), "provider": row.Slug}
				if err := log.Record(record); err != nil {
					return err
				}
			}
			if _, err := app.credentials.ChangedPrincipal(ctx, log, u); err != nil {
				return err
			}
		}
		log.AfterCommit(func() { app.forgetOIDCClient(id) })
		return log.Record(AuditRecord{Action: "auth_settings.oidc_deleted", TargetType: "oidc_provider", TargetID: row.ID,
			TargetName: row.Slug, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"before": oidcAudit(row, 0)}})
	})
}

// OIDCSeed describes a provider to create during startup.
type OIDCSeed struct {
	OIDCProviderInput
	clientSecret string
}

func NewOIDCSeed(input OIDCProviderInput, secret string) OIDCSeed {
	return OIDCSeed{OIDCProviderInput: input, clientSecret: secret}
}

// SeedOIDC creates seeded providers whose slug does not exist yet; later UI
// edits win (DEP-064).
func (app *Federation) SeedOIDC(ctx context.Context, seeds []OIDCSeed) error {
	for _, seed := range seeds {
		err := app.auditTransact(ctx, func(tx *store.Tx, log *AuditSink) error {
			exists, err := tx.Catalog.OIDCProvider.Query().Where(oidcprovider.SlugEQ(seed.Slug)).Exist(ctx)
			if err != nil || exists {
				return err
			}
			valid, err := validateOIDCInput(ctx, tx.Catalog, seed.OIDCProviderInput)
			if err != nil {
				return err
			}
			row, err := createOIDCProvider(ctx, tx.Catalog, valid, seed.clientSecret)
			if err != nil {
				return err
			}
			return log.Record(AuditRecord{Action: "auth_settings.oidc_created", System: "oidc_seed", TargetType: "oidc_provider",
				TargetID: row.ID, TargetName: row.Slug, Outcome: auditevent.OutcomeOk,
				Diff: map[string]any{"after": oidcAudit(row, len(valid.rules))}})
		})
		var p *Problem
		if errors.As(err, &p) {
			return fmt.Errorf("BONNYREAD_OIDC_SEED provider %q: %s", seed.Slug, p.Detail)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// oidcHealthCheck reports providers whose discovery fails (IAM-032). Other
// sign-in methods keep working.
type oidcHealthCheck struct{ app *Federation }

const codeOIDCUnavailable = "oidc.provider_unavailable"

func (oidcHealthCheck) ID() string              { return "oidc_providers" }
func (oidcHealthCheck) Scope() health.Scope     { return health.ScopeCluster }
func (oidcHealthCheck) Interval() time.Duration { return 5 * time.Minute }
func (oidcHealthCheck) Triggers() []string      { return nil }

func (check oidcHealthCheck) Run(ctx context.Context) ([]health.Issue, error) {
	rows, err := check.app.store.Catalog.OIDCProvider.Query().Order(ent.Asc(oidcprovider.FieldSlug)).All(ctx)
	if err != nil {
		return nil, err
	}
	var issues []health.Issue
	for _, row := range rows {
		provider, err := check.app.oidcClient(ctx, check.app.store.Catalog, row)
		if err == nil {
			_, err = provider.Discover(ctx)
		}
		if err != nil {
			issues = append(issues, health.Issue{Code: codeOIDCUnavailable, Severity: health.SeverityWarning, Subject: row.Slug,
				Args: map[string]any{"provider": row.Slug}})
		}
	}
	return issues, nil
}

// EndSessionURL is the provider's RP-initiated logout URL for the OIDC session
// with this cookie value, or "" when the session was not issued by OIDC or the
// provider advertises no end_session_endpoint (IAM-038). It is best-effort:
// local logout never waits on it.
func (app *Federation) EndSessionURL(ctx context.Context, token string) string {
	if len(token) != 43 {
		return ""
	}
	row, err := app.store.Catalog.Session.Get(ctx, TokenHash(token))
	if err != nil || row.IdentityID == "" {
		return ""
	}
	ident, err := app.store.Catalog.Identity.Get(ctx, row.IdentityID)
	if err != nil || ident.OidcProviderID == "" {
		return ""
	}
	providerRow, err := app.store.Catalog.OIDCProvider.Get(ctx, ident.OidcProviderID)
	if err != nil {
		return ""
	}
	provider, err := app.oidcClient(ctx, app.store.Catalog, providerRow)
	if err != nil {
		slog.WarnContext(ctx, "OIDC logout skipped", "provider", providerRow.Slug, "error", err)
		return ""
	}
	return provider.EndSessionURL(ctx, app.localHTTPURL+"/")
}

func (app *Federation) OIDCHealthCheck() health.Check { return oidcHealthCheck{app: app} }
