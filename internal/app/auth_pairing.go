package app

import (
	"context"
	"crypto/rand"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pairingsecret"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// Remote pairing (API-099, F3): a signed-in user creates a single-use secret
// bound to itself and an optional cap; a new device exchanges the secret, or
// its 10-character entry code, for a device credential.
const (
	remotePairingLifetime = 10 * time.Minute
	// maxLivePairingSecrets bounds unconsumed remote secrets per user.
	maxLivePairingSecrets = 10
	// pairingCodeAlphabet is Crockford base32: no I, L, O or U.
	pairingCodeAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	pairingCodeLength   = 10
)

func newPairingCode() (string, error) {
	random := make([]byte, pairingCodeLength)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	out := make([]byte, pairingCodeLength)
	for i, b := range random {
		out[i] = pairingCodeAlphabet[int(b)%len(pairingCodeAlphabet)] // 256 is a multiple of 32: no bias
	}
	return string(out), nil
}

// normalisePairingCode accepts lower case, separators and the Crockford
// look-alikes O→0 and I/L→1, so a code read aloud or typed still matches.
func normalisePairingCode(code string) (string, bool) {
	var b strings.Builder
	for _, r := range strings.ToUpper(code) {
		switch {
		case r == '-' || r == ' ':
			continue
		case r == 'O':
			r = '0'
		case r == 'I' || r == 'L':
			r = '1'
		}
		if !strings.ContainsRune(pairingCodeAlphabet, r) {
			return "", false
		}
		b.WriteRune(r)
	}
	return b.String(), b.Len() == pairingCodeLength
}

func groupPairingCode(code string) string {
	return code[:4] + "-" + code[4:8] + "-" + code[8:]
}

// CreatePairingSecret creates a remote pairing secret for the calling human
// user. The cap must lie within the caller's effective permissions (IAM-054).
func (app *App) CreatePairingSecret(ctx context.Context, input gen.PairingSecretInput) (gen.PairingSecret, error) {
	principal := httpapi.RequestMetaFrom(ctx).Principal
	if principal.Kind != string(user.KindHuman) {
		return gen.PairingSecret{}, problem(403, "forbidden", "Service accounts cannot hold device credentials.")
	}
	var permissionCap []string
	if input.Cap != nil {
		permissionCap = identity.SortedSet(*input.Cap)
		for _, perm := range permissionCap {
			if !access.ValidPermission(perm) {
				return gen.PairingSecret{}, problem(422, "validation_failed", "Unknown permission "+perm+".")
			}
			if !principal.Can(perm) {
				return gen.PairingSecret{}, problem(422, "validation_failed", "A device cannot be granted "+perm+", which you do not hold.")
			}
		}
	}
	secret, err := identity.RandomToken()
	if err != nil {
		return gen.PairingSecret{}, err
	}
	id, err := identity.RandomToken()
	if err != nil {
		return gen.PairingSecret{}, err
	}
	code, err := newPairingCode()
	if err != nil {
		return gen.PairingSecret{}, err
	}
	ctx, cancel := callContext(ctx)
	defer cancel()
	now := app.now().UTC()
	expires := now.Add(remotePairingLifetime)
	err = app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		u, err := app.credentials.CurrentUser(ctx, tx.Catalog)
		if err != nil {
			return err
		}
		if _, err := tx.Catalog.PairingSecret.Delete().Where(pairingsecret.ExpiresAtLT(now)).Exec(ctx); err != nil {
			return err
		}
		live, err := tx.Catalog.PairingSecret.Query().Where(pairingsecret.PurposeEQ(pairingsecret.PurposeRemote),
			pairingsecret.UserIDEQ(u.ID), pairingsecret.ConsumedAtIsNil(), pairingsecret.ExpiresAtGT(now)).Count(ctx)
		if err != nil {
			return err
		}
		if live >= maxLivePairingSecrets {
			return problem(409, "conflict", "Too many unused pairing codes. Wait for them to expire.")
		}
		codeHash := identity.TokenHash(code)
		create := tx.Catalog.PairingSecret.Create().SetID(identity.TokenHash(id)).SetPurpose(pairingsecret.PurposeRemote).
			SetSecretHash(identity.TokenHash(secret)).SetCodeHash(codeHash).SetUserID(u.ID).SetCreatedAt(now).SetExpiresAt(expires)
		if permissionCap != nil {
			create.SetCap(permissionCap)
		}
		if err := create.Exec(ctx); err != nil {
			if ent.IsConstraintError(err) {
				return problem(409, "conflict", "Could not allocate a pairing code. Try again.")
			}
			return err
		}
		diff := map[string]any{"purpose": "remote"}
		if permissionCap != nil {
			diff["cap"] = permissionCap
		}
		return log.Record(identity.AuditRecord{Action: "pairing.created", TargetType: "pairing_secret", TargetID: identity.TokenHash(id),
			Outcome: auditevent.OutcomeOk, Diff: diff})
	})
	if err != nil {
		return gen.PairingSecret{}, err
	}
	link := url.Values{}
	link.Set("s", app.server.InstanceID)
	urls, fingerprint := app.reachableURLs()
	link.Set("u", strings.Join(urls, ","))
	if fingerprint != "" {
		link.Set("fp", fingerprint)
	}
	link.Set("c", secret)
	body := gen.PairingSecret{Secret: secret, Code: groupPairingCode(code), ExpiresAt: expires,
		Link: "bonnyread://pair?" + link.Encode()}
	if permissionCap != nil {
		body.Cap = &permissionCap
	}
	return body, nil
}

// ClaimPairing consumes a remote secret or entry code and returns a device
// credential for its creator. Failures count against the IP's sign-in
// limiter (IAM-058) and return 401 invalid_credentials (F3 step 4).
func (app *App) ClaimPairing(ctx context.Context, input gen.PairingClaim) (string, error) {
	if !validLocalDevice(httpapi.LocalDevice{Name: input.Device.Name}) {
		return "", problem(422, "validation_failed", "Provide a device name of 1 to 64 bytes.")
	}
	var match predicate.PairingSecret
	switch {
	case input.Secret != nil:
		match = pairingsecret.SecretHashEQ(identity.TokenHash(strings.TrimSpace(*input.Secret)))
	case input.Code != nil:
		code, ok := normalisePairingCode(*input.Code)
		if !ok {
			code = "invalid:" + *input.Code // never matches; still counted below
		}
		match = pairingsecret.CodeHashEQ(identity.TokenHash(code))
	}
	ctx, cancel := callContext(ctx)
	defer cancel()
	ip := httpapi.RequestMetaFrom(ctx).IP
	var credential string
	var retry time.Duration
	failed := false
	err := app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		now := app.now().UTC()
		var err error
		if retry, err = identity.ThrottleRetry(ctx, tx.Catalog, identity.IpThrottleKeys(ip), now); err != nil || retry > 0 {
			return err
		}
		fail := func() error {
			failed = true
			if err := identity.ThrottleFail(ctx, tx.Catalog, identity.IpThrottleKeys(ip), 1, now); err != nil {
				return err
			}
			return log.Record(identity.AuditRecord{Action: "pairing.claimed", TargetType: "device", Outcome: auditevent.OutcomeDenied,
				Diff: map[string]any{"method": "remote_pairing"}})
		}
		row, err := tx.Catalog.PairingSecret.Query().Where(match, pairingsecret.PurposeEQ(pairingsecret.PurposeRemote),
			pairingsecret.ConsumedAtIsNil(), pairingsecret.ExpiresAtGT(now)).Only(ctx)
		if ent.IsNotFound(err) {
			return fail()
		}
		if err != nil {
			return err
		}
		consumed, err := tx.Catalog.PairingSecret.Update().Where(pairingsecret.IDEQ(row.ID), pairingsecret.ConsumedAtIsNil()).
			SetConsumedAt(now).Save(ctx)
		if err != nil {
			return err
		}
		if consumed != 1 {
			return fail()
		}
		u, err := tx.Catalog.User.Get(ctx, row.UserID)
		if ent.IsNotFound(err) {
			return fail()
		}
		if err != nil {
			return err
		}
		if u.Disabled || u.Kind != user.KindHuman {
			return fail()
		}
		credential, err = app.issueDevice(ctx, tx, log, u, input.Device.Name, "remote_pairing", slices.Clone(row.Cap))
		return err
	})
	switch {
	case err != nil:
		return "", err
	case retry > 0:
		return "", httpapi.Throttled(retry)
	case failed:
		return "", problem(401, "invalid_credentials", "The pairing code is invalid or expired.")
	}
	return credential, nil
}
