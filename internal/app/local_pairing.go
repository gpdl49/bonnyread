package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/localpeer"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

const localPairingLifetime = 10 * time.Minute

type localPairingState struct {
	mu      sync.Mutex
	pending map[string]localPairingAuthorization
}

type localPairingAuthorization struct {
	subject string
	device  httpapi.LocalDevice
	expires time.Time
}

func (app *App) serverMeta(ctx context.Context) (map[string]any, error) {
	complete, err := app.store.Catalog.User.Query().Exist(ctx)
	if err != nil {
		return nil, err
	}
	providers, err := app.federation.OIDCProviders(ctx)
	if err != nil {
		return nil, err
	}
	servers, err := app.federation.MediaServerSummaries(ctx)
	if err != nil {
		return nil, err
	}
	methods := []string{"password"}
	if len(providers) > 0 {
		methods = append(methods, "oidc")
	}
	if len(servers) > 0 {
		methods = append(methods, "media_server")
	}
	return map[string]any{
		"serverId": app.server.InstanceID, "name": "Bonnyread", "version": BuildVersion,
		"apiVersion": BuildVersion, "minClientApiVersion": MinClientAPIVersion,
		"signInMethods": methods, "oidcProviders": providers, "mediaServers": servers, "setupComplete": complete,
	}, nil
}

func (app *App) LocalMeta(ctx context.Context) (any, error) {
	meta, err := app.serverMeta(ctx)
	if err != nil {
		return nil, err
	}
	urls, fingerprint := app.reachableURLs()
	local := map[string]any{"httpUrls": urls}
	if fingerprint != "" {
		local["certFingerprint"] = fingerprint
	}
	meta["local"] = local
	return meta, nil
}

func (app *App) AuditLocalPeerDenied(ctx context.Context) error {
	return app.auditTransact(ctx, func(_ *store.Tx, log *identity.AuditSink) error {
		return log.Record(identity.AuditRecord{Action: "pairing.denied", System: "local_endpoint", Outcome: auditevent.OutcomeDenied,
			Diff: map[string]any{"method": "local_endpoint", "reason": "local_peer_not_allowed"}})
	})
}

func validLocalDevice(device httpapi.LocalDevice) bool {
	return len(device.Name) <= 64 && strings.TrimSpace(device.Name) != "" && utf8.ValidString(device.Name) &&
		strings.IndexFunc(device.Name, unicode.IsControl) < 0
}

func (app *App) BeginLocalPair(ctx context.Context, device httpapi.LocalDevice) (httpapi.LocalPairResult, error) {
	peer := localpeer.FromContext(ctx)
	if !peer.Allowed || peer.Subject == "" {
		return httpapi.LocalPairResult{}, errors.New("local pairing requires a verified peer")
	}
	if !validLocalDevice(device) {
		return httpapi.LocalPairResult{}, problem(422, "validation_failed", "Provide a device name of 1 to 64 bytes.")
	}
	ctx, cancel := callContext(ctx)
	defer cancel()
	var result httpapi.LocalPairResult
	err := app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		complete, err := tx.Catalog.User.Query().Exist(ctx)
		if err != nil {
			return err
		}
		if !complete {
			if !pendingLocalServer(app.server) {
				return problem(404, "not_found", "Local Owner setup is unavailable.")
			}
			result, err = app.localPairing.begin(peer.Subject, device, app.now())
			return err
		}
		result.Step = "sign-in"
		if peer.Privileged {
			return nil
		}
		link, err := tx.Catalog.LocalOSIdentity.Get(ctx, identity.TokenHash(peer.Subject))
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		u, err := tx.Catalog.User.Get(ctx, link.UserID)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if u.Disabled || u.Kind != user.KindHuman || !u.AllowLocalPairing {
			return nil
		}
		if app.totpRequired(u) {
			enrolled, err := identity.TotpEnrolled(ctx, tx.Catalog, u.ID)
			if err != nil || !enrolled {
				return err
			}
		}
		u, err = identity.BumpRights(ctx, log, u)
		if err != nil {
			return err
		}
		token, err := app.issueLocalDevice(ctx, tx, log, u, device)
		result = httpapi.LocalPairResult{DeviceCredential: token}
		return err
	})
	if err != nil {
		return httpapi.LocalPairResult{}, err
	}
	return result, nil
}

func (s *localPairingState) begin(subject string, device httpapi.LocalDevice, now time.Time) (httpapi.LocalPairResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for hash, auth := range s.pending {
		if !now.Before(auth.expires) {
			delete(s.pending, hash)
		}
	}
	if len(s.pending) >= 128 {
		return httpapi.LocalPairResult{}, httpapi.Throttled(time.Minute)
	}
	id, err := identity.RandomToken()
	if err != nil {
		return httpapi.LocalPairResult{}, err
	}
	if s.pending == nil {
		s.pending = make(map[string]localPairingAuthorization)
	}
	s.pending[identity.TokenHash(id)] = localPairingAuthorization{subject: subject, device: device, expires: now.Add(localPairingLifetime)}
	return httpapi.LocalPairResult{Step: "create-owner", PairingID: id}, nil
}

func (s *localPairingState) claim(id, subject string, device httpapi.LocalDevice, now time.Time) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hash := identity.TokenHash(id)
	auth, ok := s.pending[hash]
	if !ok || auth.subject != subject || auth.device != device || !now.Before(auth.expires) {
		return time.Time{}, problem(401, "invalid_credentials", "The pairing authorization is invalid or expired.")
	}
	delete(s.pending, hash)
	return auth.expires, nil
}

func (app *App) CompleteLocalPair(ctx context.Context, input httpapi.LocalPairComplete) (httpapi.LocalPairResult, error) {
	peer := localpeer.FromContext(ctx)
	if !peer.Allowed || peer.Subject == "" {
		return httpapi.LocalPairResult{}, errors.New("local pairing requires a verified peer")
	}
	if !validLocalDevice(input.Device) {
		return httpapi.LocalPairResult{}, problem(422, "validation_failed", "Provide a device name of 1 to 64 bytes.")
	}
	if err := identity.ValidUsername(input.Username); err != nil {
		return httpapi.LocalPairResult{}, err
	}
	if err := identity.CheckOfflinePasswordPolicy(input.Password); err != nil {
		return httpapi.LocalPairResult{}, problem(422, "validation_failed", err.Error())
	}
	if input.TOTP == nil && !app.serverLoopbackOnly() {
		return httpapi.LocalPairResult{}, problem(422, "validation_failed", "Set up two-step verification before completing pairing.")
	}
	expires, err := app.localPairing.claim(input.PairingID, peer.Subject, input.Device, app.now())
	if err != nil {
		return httpapi.LocalPairResult{}, err
	}

	ctx, cancel := callContext(ctx)
	defer cancel()
	phc, err := identity.NewBoundPasswordHash(ctx, input.Password)
	if err != nil {
		return httpapi.LocalPairResult{}, err
	}

	var result httpapi.LocalPairResult
	err = app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		now := app.now().UTC()
		if !now.Before(expires) {
			return problem(401, "invalid_credentials", "The pairing authorization expired.")
		}
		complete, err := tx.Catalog.User.Query().Exist(ctx)
		if err != nil {
			return err
		}
		if complete || !pendingLocalServer(app.server) {
			return problem(409, "conflict", "Owner setup is already complete.")
		}
		owner, err := createBootstrapOwner(ctx, tx, log, input.Username, phc)
		if err != nil {
			return err
		}
		if !peer.Privileged {
			if err := tx.Catalog.LocalOSIdentity.Create().SetID(identity.TokenHash(peer.Subject)).SetUserID(owner.ID).Exec(ctx); err != nil {
				return err
			}
		}
		if input.TOTP != nil {
			var err error
			result.RecoveryCodes, err = enrolLocalBootstrapTOTP(ctx, tx.Catalog, owner.ID, *input.TOTP, now)
			if err != nil {
				return err
			}
		}
		result.DeviceCredential, err = app.issueLocalDevice(ctx, tx, log, owner, input.Device)
		return err
	})
	if err != nil {
		return httpapi.LocalPairResult{}, err
	}
	return result, nil
}

func enrolLocalBootstrapTOTP(ctx context.Context, client *ent.Client, userID string, input httpapi.LocalTOTP, now time.Time) ([]string, error) {
	secret, err := base32NoPad.DecodeString(strings.ToUpper(input.Secret))
	if err != nil || len(secret) != totpSecretBytes {
		return nil, problem(422, "validation_failed", "Provide a 160-bit base32 TOTP seed.")
	}
	step := matchTOTP(secret, input.Code, now)
	if step == 0 {
		return nil, problem(422, "validation_failed", "The TOTP code does not match.")
	}
	if err := client.TotpSecret.Create().SetUserID(userID).SetSecret(secret).SetConfirmedAt(now).SetLastUsedStep(step).Exec(ctx); err != nil {
		return nil, err
	}
	return replaceRecoveryCodes(ctx, client, userID)
}
