package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	identityservice "github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/google/uuid"
	openapi_types "github.com/oapi-codegen/runtime/types"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity/mediaserver"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/identity"
	entmedia "github.com/gpdl49/bonnyread/internal/platform/store/ent/mediaserver"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/session"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
	"github.com/gpdl49/bonnyread/internal/platform/store/schema"
)

// Media-server sign-in (IAM-040–IAM-043, F3). The configuration lives on a
// minimal MediaServer row until a media-server connection entity for
// library scans exists (02-domain-model.md DOM-111).

// mediaServerRegistry caches one client per server row version.
type mediaServerRegistry struct {
	mu      sync.Mutex
	clients map[string]mediaServerEntry
	// plexOrigin replaces https://plex.tv (tests).
	plexOrigin string
}

type mediaServerEntry struct {
	version int
	client  *mediaserver.Client
}

func (app *App) mediaServerConfig(kind entmedia.Kind, url, machine, ca string) mediaserver.Config {
	return mediaserver.Config{Kind: mediaserver.Kind(kind), URL: url, MachineIdentifier: machine, CACertificates: ca,
		ClientIdentifier: app.server.InstanceID, Version: BuildVersion, PlexTVOrigin: app.mediaServers.plexOrigin}
}

func (app *App) mediaServerClient(row *ent.MediaServer) (*mediaserver.Client, error) {
	app.mediaServers.mu.Lock()
	defer app.mediaServers.mu.Unlock()
	if entry, ok := app.mediaServers.clients[row.ID]; ok && entry.version == row.Version {
		return entry.client, nil
	}
	client, err := mediaserver.New(app.mediaServerConfig(row.Kind, row.URL, row.MachineIdentifier, row.CaCertificates))
	if err != nil {
		return nil, err
	}
	if app.mediaServers.clients == nil {
		app.mediaServers.clients = map[string]mediaServerEntry{}
	}
	if old, ok := app.mediaServers.clients[row.ID]; ok {
		old.client.CloseIdleConnections()
	}
	app.mediaServers.clients[row.ID] = mediaServerEntry{version: row.Version, client: client}
	return client, nil
}

func (app *App) forgetMediaServerClient(id string) {
	app.mediaServers.mu.Lock()
	defer app.mediaServers.mu.Unlock()
	if old, ok := app.mediaServers.clients[id]; ok {
		old.client.CloseIdleConnections()
		delete(app.mediaServers.clients, id)
	}
}

// mediaServerSummaries lists the servers offered on the sign-in page
// (GET /meta): those whose policy is not off.
func (app *App) mediaServerSummaries(ctx context.Context) ([]map[string]any, error) {
	rows, err := app.store.Catalog.MediaServer.Query().Where(entmedia.SignInPolicyNEQ(entmedia.SignInPolicyOff)).
		Order(ent.Asc(entmedia.FieldName), ent.Asc(entmedia.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out = append(out, map[string]any{"id": row.ID, "name": row.Name, "kind": string(row.Kind)})
	}
	return out, nil
}

// signInServer loads a server that accepts sign-ins; an unknown server and
// one whose policy is off are both 404 (F3 step 3).
func signInServer(ctx context.Context, client *ent.Client, id string) (*ent.MediaServer, error) {
	row, err := client.MediaServer.Get(ctx, id)
	if ent.IsNotFound(err) || (err == nil && row.SignInPolicy == entmedia.SignInPolicyOff) {
		return nil, problem(404, "not_found", "Unknown media server.")
	}
	return row, err
}

// mediaIdentityProvider is the Identity provider of an account: `plex`,
// whose account ids are global, or `jellyfin:<serverId>` and
// `emby:<serverId>`, whose user ids are per server.
func mediaIdentityProvider(kind entmedia.Kind, account mediaserver.Account) string {
	if kind == entmedia.KindPlex {
		return "plex"
	}
	return string(kind) + ":" + account.ServerID
}

// mediaThrottleKeys are the limiter keys of a sign-in (IAM-058): the IP, and
// for a password sign-in also the username at this server and the pair. The
// username is namespaced, so failures here never delay local password
// sign-ins of a bonnyread user with the same name.
func mediaThrottleKeys(ip string, row *ent.MediaServer, input gen.MediaServerSignIn) []identityservice.ThrottleKey {
	if row.Kind == entmedia.KindPlex {
		return identityservice.IpThrottleKeys(ip)
	}
	return identityservice.ThrottleKeys(ip, string(row.Kind)+":"+row.ID+":"+strings.TrimSpace(deref(input.Username)))
}

// verifyMediaAccount checks the credentials with the server. The Plex token
// and the password are used only here and are not stored (IAM-042).
func (app *App) verifyMediaAccount(ctx context.Context, row *ent.MediaServer, input gen.MediaServerSignIn) (mediaserver.Account, error) {
	client, err := app.mediaServerClient(row)
	if err != nil {
		return mediaserver.Account{}, err
	}
	if row.Kind == entmedia.KindPlex {
		if deref(input.PlexToken) == "" {
			return mediaserver.Account{}, problem(422, "validation_failed", "Sign in to Plex and send the Plex token.")
		}
		return client.VerifyPlex(ctx, *input.PlexToken)
	}
	if deref(input.PlexToken) != "" {
		return mediaserver.Account{}, problem(422, "validation_failed", "Send the username and password of this server.")
	}
	return client.AuthenticateByName(ctx, strings.TrimSpace(deref(input.Username)), deref(input.Password))
}

// mediaDenial rolls the sign-in transaction back and refuses the login.
type mediaDenial struct {
	code string
	user *ent.User
}

func (e *mediaDenial) Error() string { return e.code }

var mediaDenialDetail = map[string]string{
	"invalid_credentials": "The media-server account or password is invalid.",
	"no_server_access":    "This account has no access to this media server.",
	"not_provisioned":     "This account is not set up on this server. Ask the Owner to add you.",
	"account_disabled":    "This account is disabled.",
}

var mediaDenialStatus = map[string]int{"invalid_credentials": 401}

// mediaDenied records a refused sign-in as `auth.login` denied with method
// media_server and returns its problem. Credential failures and accounts
// without access count against the limiter (IAM-058); policy refusals do not.
// work, when set, runs in the same transaction (IAM-042 revocation).
func (app *App) mediaDenied(ctx context.Context, row *ent.MediaServer, u *ent.User, code string, keys []identityservice.ThrottleKey,
	work func(*store.Tx, *identityservice.AuditSink) (*ent.User, error)) error {
	err := app.auditTransact(ctx, func(tx *store.Tx, log *identityservice.AuditSink) error {
		if code == "invalid_credentials" || code == "no_server_access" {
			if err := identityservice.ThrottleFail(ctx, tx.Catalog, keys, 1, app.now().UTC()); err != nil {
				return err
			}
		}
		if work != nil {
			affected, err := work(tx, log)
			if err != nil {
				return err
			}
			if affected != nil {
				u = affected
			}
		}
		record := identityservice.AuditRecord{TargetType: "user"}
		if u != nil {
			record = identityservice.UserTarget(u)
		}
		record.Action, record.Outcome = "auth.login", auditevent.OutcomeDenied
		record.Diff = map[string]any{"method": "media_server", "mediaServer": row.ID, "kind": string(row.Kind), "reason": code}
		return log.Record(record)
	})
	if err != nil {
		return err
	}
	status := mediaDenialStatus[code]
	if status == 0 {
		status = 403
	}
	return problem(status, code, mediaDenialDetail[code])
}

// mediaUnavailable maps an unreachable plex.tv or server to 503.
func mediaUnavailable(ctx context.Context, row *ent.MediaServer, err error) error {
	slog.WarnContext(ctx, "Media-server sign-in check failed", "mediaServer", row.ID, "kind", string(row.Kind), "error", err)
	return problem(503, "provider_unavailable", "The media server could not be reached. Try again later or use another sign-in method.")
}

// SignInWithMediaServer is F3. The limiter is checked first; credential
// failures, accounts without access and policy refusals are audited.
func (app *App) SignInWithMediaServer(ctx context.Context, serverID string, input gen.MediaServerSignIn) (identityservice.LoginSession, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	ip := httpapi.RequestMetaFrom(ctx).IP
	retry, err := identityservice.ThrottleRetry(ctx, app.store.Catalog, identityservice.IpThrottleKeys(ip), app.now().UTC())
	if err != nil {
		return identityservice.LoginSession{}, err
	}
	if retry > 0 {
		return identityservice.LoginSession{}, httpapi.Throttled(retry)
	}
	row, err := signInServer(ctx, app.store.Catalog, serverID)
	if err != nil {
		return identityservice.LoginSession{}, err
	}
	keys := mediaThrottleKeys(ip, row, input)
	if retry, err = identityservice.ThrottleRetry(ctx, app.store.Catalog, keys, app.now().UTC()); err != nil {
		return identityservice.LoginSession{}, err
	}
	if retry > 0 {
		return identityservice.LoginSession{}, httpapi.Throttled(retry)
	}
	account, err := app.verifyMediaAccount(ctx, row, input)
	switch {
	case errors.Is(err, mediaserver.ErrInvalidCredentials):
		return identityservice.LoginSession{}, app.mediaDenied(ctx, row, nil, "invalid_credentials", keys, nil)
	case errors.Is(err, mediaserver.ErrNoAccess):
		return identityservice.LoginSession{}, app.mediaDenied(ctx, row, nil, "no_server_access", keys,
			func(tx *store.Tx, log *identityservice.AuditSink) (*ent.User, error) {
				return app.mediaAccessLost(ctx, log, row, account)
			})
	case errors.Is(err, mediaserver.ErrUnavailable):
		return identityservice.LoginSession{}, mediaUnavailable(ctx, row, err)
	case err != nil:
		return identityservice.LoginSession{}, err
	}
	var result identityservice.LoginSession
	err = app.auditTransact(ctx, func(tx *store.Tx, log *identityservice.AuditSink) error {
		var err error
		result, err = app.mediaSignIn(ctx, tx, log, row, account, keys)
		return err
	})
	var denied *mediaDenial
	if errors.As(err, &denied) {
		return identityservice.LoginSession{}, app.mediaDenied(ctx, row, denied.user, denied.code, keys, nil)
	}
	return result, err
}

// mediaSignIn resolves or provisions the user and starts a session issued
// by the identity, inside one transaction.
func (app *App) mediaSignIn(ctx context.Context, tx *store.Tx, log *identityservice.AuditSink, row *ent.MediaServer, account mediaserver.Account, keys []identityservice.ThrottleKey) (identityservice.LoginSession, error) {
	client := tx.Catalog
	provider := mediaIdentityProvider(row.Kind, account)
	ident, err := client.Identity.Query().Where(identity.ProviderEQ(provider), identity.SubjectEQ(account.ID)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return identityservice.LoginSession{}, err
	}
	var u *ent.User
	created := false
	switch {
	case ident != nil:
		if u, err = client.User.Get(ctx, ident.UserID); err != nil {
			return identityservice.LoginSession{}, err
		}
		if ident.Disabled && !lostAccess(ident) {
			return identityservice.LoginSession{}, &mediaDenial{code: "account_disabled", user: u}
		}
	case row.SignInPolicy != entmedia.SignInPolicyAnyoneWithAccess:
		return identityservice.LoginSession{}, &mediaDenial{code: "not_provisioned"}
	default:
		// The first Owner comes only from the bootstrap paths (IAM-002).
		hasOwner, err := ownerExists(ctx, client)
		if err != nil {
			return identityservice.LoginSession{}, err
		}
		if !hasOwner {
			return identityservice.LoginSession{}, &mediaDenial{code: "not_provisioned"}
		}
		if u, err = createMediaUser(ctx, client, log, row, account); err != nil {
			return identityservice.LoginSession{}, err
		}
		// One assignment from the server's current default (IAM-043); later
		// default changes do not touch it.
		spec := scopeSpec(user.Role(row.DefaultRole), row.DefaultScope)
		spec.Source = roleassignment.SourceMediaServerDefault
		if _, err := identityservice.CreateAssignment(ctx, log, u, spec, "media_server:"+row.ID, true); err != nil {
			return identityservice.LoginSession{}, err
		}
		created = true
	}
	// Service accounts never hold media-server identities (IAM-010).
	if u.Disabled || u.Kind != user.KindHuman {
		return identityservice.LoginSession{}, &mediaDenial{code: "account_disabled", user: u}
	}
	ident, changed, err := saveMediaIdentity(ctx, client, log, u, ident, row, provider, account)
	if err != nil {
		return identityservice.LoginSession{}, err
	}
	if created || changed {
		if u, err = app.credentials.ChangedPrincipal(ctx, log, u); err != nil {
			return identityservice.LoginSession{}, err
		}
	}
	session, err := identityservice.StartIdentitySession(ctx, client, log, u, ident.ID, map[string]any{
		"method": "media_server", "mediaServer": row.ID, "kind": string(row.Kind), "access": string(account.Access)})
	if err != nil {
		return identityservice.LoginSession{}, err
	}
	if err := identityservice.ThrottleClear(ctx, client, keys); err != nil {
		return identityservice.LoginSession{}, err
	}
	if app.totpRequired(u) {
		enrolled, err := identityservice.TotpEnrolled(ctx, client, u.ID)
		if err != nil {
			return identityservice.LoginSession{}, err
		}
		if !enrolled {
			session.Step = identityservice.LoginStepEnrolTOTP
		}
	}
	return session, nil
}

// lostAccess reports an identity disabled because its server reported the
// account lost access (IAM-042), which a later successful check restores.
func lostAccess(ident *ent.Identity) bool {
	return ident.Disabled && ident.Claims["access"] == "lost"
}

func mediaClaims(row *ent.MediaServer, account mediaserver.Account) map[string]any {
	claims := map[string]any{"username": account.Username, "access": string(account.Access), "mediaServer": row.ID}
	if account.ServerID != "" {
		claims["serverId"] = account.ServerID
	}
	return claims
}

// saveMediaIdentity creates the identity for u, or records the successful
// check on the existing one, re-enabling it when it was disabled only for
// lost access. An identity change bumps principal_version (IAM-016) through
// the caller.
func saveMediaIdentity(ctx context.Context, client *ent.Client, log *identityservice.AuditSink, u *ent.User, ident *ent.Identity,
	row *ent.MediaServer, provider string, account mediaserver.Account) (*ent.Identity, bool, error) {
	now := time.Now().UTC()
	if ident == nil {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, false, err
		}
		ident, err = client.Identity.Create().SetID(id.String()).SetUserID(u.ID).SetProvider(provider).SetSubject(account.ID).
			SetMediaServerID(row.ID).SetClaims(mediaClaims(row, account)).SetCreatedAt(now).SetLastVerifiedAt(now).Save(ctx)
		if err != nil {
			return nil, false, err
		}
		record := identityservice.UserTarget(u)
		record.Action, record.Outcome = "identity.linked", auditevent.OutcomeOk
		record.Diff = map[string]any{"provider": string(row.Kind), "mediaServer": row.ID}
		return ident, true, log.Record(record)
	}
	restore := lostAccess(ident)
	update := client.Identity.UpdateOne(ident).SetClaims(mediaClaims(row, account)).SetLastVerifiedAt(now)
	if restore {
		update.SetDisabled(false)
	}
	ident, err := update.Save(ctx)
	if err != nil || !restore {
		return ident, false, err
	}
	record := identityservice.UserTarget(u)
	record.Action, record.Outcome = "identity.enabled", auditevent.OutcomeOk
	record.Diff = map[string]any{"provider": string(row.Kind), "mediaServer": row.ID, "reason": "access_restored"}
	return ident, true, log.Record(record)
}

// mediaAccessLost applies IAM-042 when the server reports that a known
// account lost access: the identity is disabled, the sessions it issued are
// revoked and principal_version is bumped (IAM-016). Only the server that
// created the identity can disable it, so losing one Plex server does not
// lock the account out of another. It returns the affected user, if any.
func (app *App) mediaAccessLost(ctx context.Context, log *identityservice.AuditSink, row *ent.MediaServer, account mediaserver.Account) (*ent.User, error) {
	if account.ID == "" {
		return nil, nil
	}
	client := log.Tx().Catalog
	ident, err := client.Identity.Query().Where(identity.ProviderEQ(mediaIdentityProvider(row.Kind, account)),
		identity.SubjectEQ(account.ID)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	u, err := client.User.Get(ctx, ident.UserID)
	if err != nil {
		return nil, err
	}
	if ident.Disabled || ident.MediaServerID != row.ID {
		return u, nil
	}
	claims := ident.Claims
	if claims == nil {
		claims = map[string]any{}
	}
	claims["access"] = "lost"
	if err := client.Identity.UpdateOne(ident).SetDisabled(true).SetClaims(claims).Exec(ctx); err != nil {
		return nil, err
	}
	sessions, err := revokeIdentitySessions(ctx, client, log, ident.ID)
	if err != nil {
		return nil, err
	}
	if u, err = app.credentials.ChangedPrincipal(ctx, log, u); err != nil {
		return nil, err
	}
	record := identityservice.UserTarget(u)
	record.Action, record.Outcome, record.System = "identity.disabled", auditevent.OutcomeOk, "media_server"
	record.Diff = map[string]any{"provider": string(row.Kind), "mediaServer": row.ID, "reason": "access_lost",
		"revoked": map[string]any{"sessions": sessions}}
	return u, log.Record(record)
}

// revokeIdentitySessions deletes the sessions an identity issued and closes
// their event streams after the commit. It returns how many were revoked.
func revokeIdentitySessions(ctx context.Context, client *ent.Client, log *identityservice.AuditSink, identityIDs ...string) (int, error) {
	if len(identityIDs) == 0 {
		return 0, nil
	}
	ids, err := client.Session.Query().Where(session.IdentityIDIn(identityIDs...)).IDs(ctx)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	if _, err := client.Session.Delete().Where(session.IDIn(ids...)).Exec(ctx); err != nil {
		return 0, err
	}
	log.AfterCommit(func() { httpapi.CloseSessionStreams(log.Context(), ids) })
	return len(ids), nil
}

// createMediaUser provisions a human user without a password. A taken or
// invalid username gets a numeric suffix or a name derived from the account;
// it never links to the existing user (IAM-011).
func createMediaUser(ctx context.Context, client *ent.Client, log *identityservice.AuditSink, row *ent.MediaServer, account mediaserver.Account) (*ent.User, error) {
	base := strings.TrimSpace(account.Username)
	if identityservice.ValidUsername(base) != nil {
		sum := sha256.Sum256([]byte(mediaIdentityProvider(row.Kind, account) + "\x00" + account.ID))
		base = string(row.Kind) + "-" + hex.EncodeToString(sum[:4])
	}
	name := ""
	for i := 1; i <= 100; i++ {
		candidate := base
		if i > 1 {
			suffix := "-" + strconv.Itoa(i)
			candidate = truncateRunes(base, 64-len(suffix)) + suffix
		}
		taken, err := client.User.Query().Where(user.UsernameFoldedEQ(identityservice.FoldUsername(candidate))).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if !taken {
			name = candidate
			break
		}
	}
	if name == "" {
		return nil, &mediaDenial{code: "not_provisioned"}
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	u, err := client.User.Create().SetID(id.String()).SetKind(user.KindHuman).SetUsername(name).
		SetUsernameFolded(identityservice.FoldUsername(name)).SetRole(user.Role(row.DefaultRole)).SetCreatedBy("media_server:" + row.ID).Save(ctx)
	if err != nil {
		return nil, err
	}
	record := identityservice.UserTarget(u)
	record.Action, record.Outcome, record.System = "user.created", auditevent.OutcomeOk, "media_server"
	record.Diff = map[string]any{"after": map[string]any{"kind": "human"}, "mediaServer": row.ID, "provider": string(row.Kind)}
	return u, log.Record(record)
}

// LinkMediaServer links a media-server identity to the signed-in user, who
// proves the account in the same request (IAM-011). Service accounts cannot
// hold one (IAM-010).
func (app *App) LinkMediaServer(ctx context.Context, serverID string, input gen.MediaServerSignIn) error {
	ctx, cancel := callContext(ctx)
	defer cancel()
	ip := httpapi.RequestMetaFrom(ctx).IP
	row, err := signInServer(ctx, app.store.Catalog, serverID)
	if err != nil {
		return err
	}
	keys := mediaThrottleKeys(ip, row, input)
	retry, err := identityservice.ThrottleRetry(ctx, app.store.Catalog, keys, app.now().UTC())
	if err != nil {
		return err
	}
	if retry > 0 {
		return httpapi.Throttled(retry)
	}
	account, err := app.verifyMediaAccount(ctx, row, input)
	switch {
	case errors.Is(err, mediaserver.ErrInvalidCredentials):
		if err := app.linkDenied(ctx, row, keys, "invalid_credentials"); err != nil {
			return err
		}
		return problem(422, "validation_failed", mediaDenialDetail["invalid_credentials"])
	case errors.Is(err, mediaserver.ErrNoAccess):
		if err := app.linkDenied(ctx, row, keys, "no_server_access"); err != nil {
			return err
		}
		return problem(403, "no_server_access", mediaDenialDetail["no_server_access"])
	case errors.Is(err, mediaserver.ErrUnavailable):
		return mediaUnavailable(ctx, row, err)
	case err != nil:
		return err
	}
	return app.credentials.UserChange(ctx, "authenticated", func(tx *store.Tx, log *identityservice.AuditSink, actor *ent.User) error {
		if actor.Kind != user.KindHuman {
			return &identityservice.DeniedError{Detail: "Service accounts cannot link sign-in identities."}
		}
		provider := mediaIdentityProvider(row.Kind, account)
		ident, err := tx.Catalog.Identity.Query().Where(identity.ProviderEQ(provider), identity.SubjectEQ(account.ID)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		if ident != nil && ident.UserID != actor.ID {
			return problem(409, "conflict", "This media-server account is linked to another user.")
		}
		if ident != nil && ident.Disabled && !lostAccess(ident) {
			return problem(409, "conflict", "This media-server identity is disabled.")
		}
		_, changed, err := saveMediaIdentity(ctx, tx.Catalog, log, actor, ident, row, provider, account)
		if err != nil {
			return err
		}
		if err := identityservice.ThrottleClear(ctx, tx.Catalog, keys); err != nil {
			return err
		}
		if changed {
			_, err = app.credentials.ChangedPrincipal(ctx, log, actor)
		}
		return err
	})
}

func (app *App) linkDenied(ctx context.Context, row *ent.MediaServer, keys []identityservice.ThrottleKey, reason string) error {
	return app.auditTransact(ctx, func(tx *store.Tx, log *identityservice.AuditSink) error {
		if err := identityservice.ThrottleFail(ctx, tx.Catalog, keys, 1, app.now().UTC()); err != nil {
			return err
		}
		actor, err := app.credentials.CurrentUser(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		record := identityservice.UserTarget(actor)
		record.Action, record.Outcome = "identity.linked", auditevent.OutcomeDenied
		record.Diff = map[string]any{"provider": string(row.Kind), "mediaServer": row.ID, "reason": reason}
		return log.Record(record)
	})
}

// ListMediaServers is GET /api/v1/media-servers.
func (app *App) ListMediaServers(ctx context.Context) (gen.MediaServers, error) {
	rows, err := app.store.Catalog.MediaServer.Query().Order(ent.Asc(entmedia.FieldName), ent.Asc(entmedia.FieldID)).All(ctx)
	if err != nil {
		return gen.MediaServers{}, err
	}
	out := gen.MediaServers{Items: make([]gen.MediaServer, 0, len(rows))}
	for _, row := range rows {
		out.Items = append(out.Items, mediaServerBody(row))
	}
	return out, nil
}

func mediaServerBody(row *ent.MediaServer) gen.MediaServer {
	id, _ := uuid.Parse(row.ID)
	body := gen.MediaServer{Id: openapi_types.UUID(id), Kind: gen.MediaServerKind(row.Kind), Name: row.Name, Url: row.URL,
		SignInPolicy: gen.MediaServerSignInPolicy(row.SignInPolicy), DefaultRole: gen.AssignableRole(row.DefaultRole),
		DefaultScope: scopeBody(row.DefaultScope)}
	if row.MachineIdentifier != "" {
		body.MachineIdentifier = &row.MachineIdentifier
	}
	if row.CaCertificates != "" {
		body.CaCertificates = &row.CaCertificates
	}
	return body
}

// mediaServerInput is a validated server input.
type mediaServerInput struct {
	kind    entmedia.Kind
	name    string
	url     string
	machine string
	policy  entmedia.SignInPolicy
	role    entmedia.DefaultRole
	scope   schema.AssignmentScope
	ca      string
}

// validateMediaServerInput checks everything but the Plex machine
// identifier, which may need a request to the server.
func validateMediaServerInput(ctx context.Context, client *ent.Client, input gen.MediaServerInput) (mediaServerInput, error) {
	invalid := func(detail string) (mediaServerInput, error) {
		return mediaServerInput{}, problem(422, "validation_failed", detail)
	}
	out := mediaServerInput{kind: entmedia.Kind(input.Kind), name: strings.TrimSpace(input.Name),
		url: strings.TrimRight(strings.TrimSpace(input.Url), "/"), policy: entmedia.SignInPolicyOff, role: entmedia.DefaultRoleRequester}
	if entmedia.KindValidator(out.kind) != nil {
		return invalid("The kind is plex, jellyfin or emby.")
	}
	if out.name == "" || len(out.name) > 128 {
		return invalid("Provide a name of 1 to 128 bytes.")
	}
	if len(out.url) > 512 || mediaserver.ValidateURL(out.url) != nil {
		return invalid("The URL must be an http or https URL without credentials, query or fragment.")
	}
	if input.MachineIdentifier != nil {
		out.machine = strings.TrimSpace(*input.MachineIdentifier)
	}
	if out.kind != entmedia.KindPlex && out.machine != "" {
		return invalid("Only Plex servers have a machine identifier.")
	}
	if len(out.machine) > 128 || strings.ContainsAny(out.machine, " \t\r\n") {
		return invalid("The machine identifier is a single word of at most 128 bytes.")
	}
	if input.SignInPolicy != nil {
		out.policy = entmedia.SignInPolicy(*input.SignInPolicy)
		if entmedia.SignInPolicyValidator(out.policy) != nil {
			return invalid("Unknown sign-in policy.")
		}
	}
	if input.DefaultRole != nil {
		out.role = entmedia.DefaultRole(*input.DefaultRole)
	}
	// The default role is never Owner or Service (IAM-040).
	if entmedia.DefaultRoleValidator(out.role) != nil {
		return invalid("Choose a default role other than Owner or Service.")
	}
	scope, err := validScope(ctx, client, user.Role(out.role), input.DefaultScope)
	if err != nil {
		return mediaServerInput{}, err
	}
	out.scope = scope
	if input.CaCertificates != nil {
		out.ca = strings.TrimSpace(*input.CaCertificates)
	}
	if _, err := mediaserver.New(mediaserver.Config{Kind: mediaserver.Kind(out.kind), URL: out.url, CACertificates: out.ca}); err != nil {
		return invalid(err.Error() + ".")
	}
	return out, nil
}

// resolveMachineIdentifier reads a Plex server's machine identifier from
// <url>/identity when the input omits it.
func (app *App) resolveMachineIdentifier(ctx context.Context, valid *mediaServerInput) error {
	if valid.kind != entmedia.KindPlex || valid.machine != "" {
		return nil
	}
	client, err := mediaserver.New(app.mediaServerConfig(valid.kind, valid.url, "", valid.ca))
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	machine, err := client.PlexMachineIdentifier(ctx)
	if err != nil || len(machine) > 128 {
		return problem(422, "validation_failed", "The Plex server did not report its machine identifier. Enter it, or check the URL.")
	}
	valid.machine = machine
	return nil
}

// mediaServerAudit is the audited form of a server.
func mediaServerAudit(row *ent.MediaServer) map[string]any {
	return map[string]any{"kind": string(row.Kind), "name": row.Name, "url": row.URL, "machineIdentifier": row.MachineIdentifier,
		"signInPolicy": string(row.SignInPolicy), "defaultRole": string(row.DefaultRole), "defaultScope": row.DefaultScope,
		"caCertificates": row.CaCertificates != ""}
}

// mediaServerChange is Owner-only, like the OIDC providers (IAM-073).
func (app *App) mediaServerChange(ctx context.Context, work func(*store.Tx, *identityservice.AuditSink, *ent.User) error) error {
	return app.credentials.UserChange(ctx, "auth_settings:manage", func(tx *store.Tx, log *identityservice.AuditSink, actor *ent.User) error {
		if actor.Role != user.RoleOwner {
			return &identityservice.DeniedError{Detail: "Only an Owner may change media-server sign-in."}
		}
		return work(tx, log, actor)
	})
}

// CreateMediaServer adds a server for sign-in.
func (app *App) CreateMediaServer(ctx context.Context, input gen.MediaServerInput) (gen.MediaServer, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	valid, err := validateMediaServerInput(ctx, app.store.Catalog, input)
	if err != nil {
		return gen.MediaServer{}, err
	}
	if err := app.resolveMachineIdentifier(ctx, &valid); err != nil {
		return gen.MediaServer{}, err
	}
	var result gen.MediaServer
	err = app.mediaServerChange(ctx, func(tx *store.Tx, log *identityservice.AuditSink, _ *ent.User) error {
		// Library groups are checked again inside the transaction.
		if _, err := validateMediaServerInput(ctx, tx.Catalog, input); err != nil {
			return err
		}
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		create := tx.Catalog.MediaServer.Create().SetID(id.String()).SetKind(valid.kind).SetName(valid.name).SetURL(valid.url).
			SetSignInPolicy(valid.policy).SetDefaultRole(valid.role).SetDefaultScope(valid.scope)
		if valid.machine != "" {
			create.SetMachineIdentifier(valid.machine)
		}
		if valid.ca != "" {
			create.SetCaCertificates(valid.ca)
		}
		row, err := create.Save(ctx)
		if err != nil {
			return err
		}
		if err := log.Record(identityservice.AuditRecord{Action: "auth_settings.media_server_created", TargetType: "media_server", TargetID: row.ID,
			TargetName: row.Name, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"after": mediaServerAudit(row)}}); err != nil {
			return err
		}
		result = mediaServerBody(row)
		return nil
	})
	return result, err
}

// ReplaceMediaServer replaces a server's settings. A new default role or
// scope does not change existing assignments (IAM-043).
func (app *App) ReplaceMediaServer(ctx context.Context, id string, input gen.MediaServerInput) (gen.MediaServer, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	before, err := app.store.Catalog.MediaServer.Get(ctx, id)
	if ent.IsNotFound(err) {
		return gen.MediaServer{}, problem(404, "not_found", "Unknown media server.")
	}
	if err != nil {
		return gen.MediaServer{}, err
	}
	valid, err := validateMediaServerInput(ctx, app.store.Catalog, input)
	if err != nil {
		return gen.MediaServer{}, err
	}
	if valid.kind != before.Kind {
		return gen.MediaServer{}, problem(422, "validation_failed", "The kind of a media server cannot change.")
	}
	if valid.machine == "" && valid.url == before.URL {
		valid.machine = before.MachineIdentifier
	}
	if err := app.resolveMachineIdentifier(ctx, &valid); err != nil {
		return gen.MediaServer{}, err
	}
	var result gen.MediaServer
	err = app.mediaServerChange(ctx, func(tx *store.Tx, log *identityservice.AuditSink, _ *ent.User) error {
		current, err := tx.Catalog.MediaServer.Get(ctx, id)
		if ent.IsNotFound(err) {
			return problem(404, "not_found", "Unknown media server.")
		}
		if err != nil {
			return err
		}
		if _, err := validateMediaServerInput(ctx, tx.Catalog, input); err != nil {
			return err
		}
		update := tx.Catalog.MediaServer.UpdateOne(current).SetName(valid.name).SetURL(valid.url).SetSignInPolicy(valid.policy).
			SetDefaultRole(valid.role).SetDefaultScope(valid.scope).AddVersion(1).SetUpdatedAt(time.Now().UTC())
		if valid.machine != "" {
			update.SetMachineIdentifier(valid.machine)
		} else {
			update.ClearMachineIdentifier()
		}
		if valid.ca != "" {
			update.SetCaCertificates(valid.ca)
		} else {
			update.ClearCaCertificates()
		}
		row, err := update.Save(ctx)
		if err != nil {
			return err
		}
		if err := log.Record(identityservice.AuditRecord{Action: "auth_settings.media_server_changed", TargetType: "media_server", TargetID: row.ID,
			TargetName: row.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"before": mediaServerAudit(current), "after": mediaServerAudit(row)}}); err != nil {
			return err
		}
		log.AfterCommit(func() { app.forgetMediaServerClient(id) })
		result = mediaServerBody(row)
		return nil
	})
	return result, err
}

// DeleteMediaServer removes the server and the identities its sign-in
// created, revoking the sessions they issued and bumping each affected user
// (IAM-016). Accounts and role assignments stay.
func (app *App) DeleteMediaServer(ctx context.Context, id string) error {
	return app.mediaServerChange(ctx, func(tx *store.Tx, log *identityservice.AuditSink, _ *ent.User) error {
		row, err := tx.Catalog.MediaServer.Get(ctx, id)
		if ent.IsNotFound(err) {
			return problem(404, "not_found", "Unknown media server.")
		}
		if err != nil {
			return err
		}
		idents, err := tx.Catalog.Identity.Query().Where(identity.MediaServerIDEQ(id)).Order(ent.Asc(identity.FieldUserID)).All(ctx)
		if err != nil {
			return err
		}
		identIDs := make([]string, 0, len(idents))
		users := []string{}
		for _, ident := range idents {
			identIDs = append(identIDs, ident.ID)
			if len(users) == 0 || users[len(users)-1] != ident.UserID {
				users = append(users, ident.UserID)
			}
		}
		if _, err := revokeIdentitySessions(ctx, tx.Catalog, log, identIDs...); err != nil {
			return err
		}
		if _, err := tx.Catalog.Identity.Delete().Where(identity.MediaServerIDEQ(id)).Exec(ctx); err != nil {
			return err
		}
		if err := tx.Catalog.MediaServer.DeleteOne(row).Exec(ctx); err != nil {
			return err
		}
		for _, userID := range users {
			u, err := tx.Catalog.User.Get(ctx, userID)
			if err != nil {
				return err
			}
			if _, err := app.credentials.ChangedPrincipal(ctx, log, u); err != nil {
				return err
			}
		}
		log.AfterCommit(func() { app.forgetMediaServerClient(id) })
		return log.Record(identityservice.AuditRecord{Action: "auth_settings.media_server_deleted", TargetType: "media_server", TargetID: row.ID,
			TargetName: row.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"before": mediaServerAudit(row), "identities": len(idents)}})
	})
}
