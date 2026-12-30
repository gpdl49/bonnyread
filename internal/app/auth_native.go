package app

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// Native sign-in (11-api-and-clients.md API-102). A native app signs in like
// the web UI, and the session that sign-in creates is replaced by a device
// credential in the same transaction. For OIDC in the system browser the
// session travels to the app inside a single-use exchange code: the session
// token sealed with AES-GCM under a key derived from the catalog-wide OIDC
// state key, so any node can open it, together with the app's S256 code
// challenge and a 60-second expiry. Converting the session deletes it, which
// makes the code single-use.

const nativeExchangeLifetime = 60 * time.Second

var _ httpapi.NativeSignInBackend = (*App)(nil)

type nativeExchange struct {
	Token     string `json:"t"`
	Challenge string `json:"c"`
	Expires   int64  `json:"e"`
}

// NativeDevice converts a session created moments ago by a sign-in into a
// device credential (audited as pairing.claimed with the sign-in method).
func (app *App) NativeDevice(ctx context.Context, sessionToken, device, method string) (string, error) {
	var credential string
	refused := false
	err := app.auditTransact(ctx, func(tx *store.Tx, log *identity.AuditSink) error {
		row, err := tx.Catalog.Session.Get(ctx, identity.TokenHash(sessionToken))
		if ent.IsNotFound(err) {
			refused = true
			return nil
		}
		if err != nil {
			return err
		}
		// Single use: the session is deleted even when the conversion is
		// refused, so the refusals below commit rather than roll back.
		if err := tx.Catalog.Session.DeleteOneID(row.ID).Exec(ctx); err != nil {
			return err
		}
		// Sessions expire on the wall clock, as authenticate checks them.
		if !time.Now().Before(row.ExpiresAt) || row.UserID == "" {
			refused = true
			return nil
		}
		u, err := tx.Catalog.User.Get(ctx, row.UserID)
		if err != nil {
			return err
		}
		if u.Disabled || u.PrincipalVersion != row.PrincipalVersion {
			refused = true
			return nil
		}
		credential, err = app.issueDevice(ctx, tx, log, u, device, method+"_native", nil)
		return err
	})
	if err == nil && refused {
		err = problem(401, "invalid_credentials", "The sign-in could not be completed. Try again.")
	}
	return credential, err
}

// StartNativeOIDC starts an OIDC sign-in whose callback answers the app.
func (app *App) StartNativeOIDC(ctx context.Context, slug, redirect, codeChallenge string) (identity.OIDCStart, error) {
	if redirect == "" || codeChallenge == "" {
		return identity.OIDCStart{}, problem(422, "validation_failed", "A native sign-in needs a redirect and a code challenge.")
	}
	value, err := app.federation.StartOIDCWithRedirect(ctx, slug, redirect, codeChallenge)
	return value, httpapi.IdentityProblem(err)
}

// NativeOIDCRedirect reads the native redirect from a valid state cookie.
func (app *App) NativeOIDCRedirect(ctx context.Context, cookie string) (string, string) {
	if cookie == "" {
		return "", ""
	}
	key, err := app.federation.OIDCStateKey(ctx)
	if err != nil {
		return "", ""
	}
	login, ok := identity.OpenOIDCLogin(key, cookie, app.now())
	if !ok || login.Redirect == "" || login.Challenge == "" {
		return "", ""
	}
	return login.Redirect, login.Challenge
}

func (app *App) nativeExchangeAEAD(ctx context.Context) (cipher.AEAD, error) {
	stateKey, err := app.federation.OIDCStateKey(ctx)
	if err != nil {
		return nil, err
	}
	key := sha256.Sum256(append([]byte("bonnyread native exchange v1\x00"), stateKey...))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// NativeExchangeCode seals the session of a completed native OIDC sign-in.
func (app *App) NativeExchangeCode(ctx context.Context, sessionToken, codeChallenge string) (string, error) {
	aead, err := app.nativeExchangeAEAD(ctx)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(nativeExchange{Token: sessionToken, Challenge: codeChallenge,
		Expires: app.now().Add(nativeExchangeLifetime).Unix()})
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, payload, nil)), nil
}

// NativeExchange completes a native OIDC sign-in. Every failure counts
// against the caller's IP in the sign-in limiter (IAM-058).
func (app *App) NativeExchange(ctx context.Context, code, verifier, device string) (string, error) {
	keys := identity.IpThrottleKeys(httpapi.RequestMetaFrom(ctx).IP)
	retry, err := identity.ThrottleRetry(ctx, app.store.Catalog, keys, app.now().UTC())
	if err != nil {
		return "", err
	}
	if retry > 0 {
		return "", httpapi.Throttled(retry)
	}
	exchange, ok, err := app.openNativeExchange(ctx, code)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if !ok || subtle.ConstantTimeCompare([]byte(challenge), []byte(exchange.Challenge)) != 1 {
		return "", httpapi.IdentityProblem(app.credentials.LoginDenied(ctx, nil, "oidc_native", keys, 1))
	}
	credential, err := app.NativeDevice(ctx, exchange.Token, device, "oidc")
	var p *httpapi.Problem
	if errors.As(err, &p) && p.Status == 401 {
		return "", httpapi.IdentityProblem(app.credentials.LoginDenied(ctx, nil, "oidc_native", keys, 1))
	}
	return credential, err
}

func (app *App) openNativeExchange(ctx context.Context, code string) (nativeExchange, bool, error) {
	aead, err := app.nativeExchangeAEAD(ctx)
	if err != nil {
		return nativeExchange{}, false, err
	}
	sealed, err := base64.RawURLEncoding.DecodeString(code)
	if err != nil || len(sealed) < aead.NonceSize()+aead.Overhead() {
		return nativeExchange{}, false, nil
	}
	payload, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], nil)
	if err != nil {
		return nativeExchange{}, false, nil
	}
	var exchange nativeExchange
	if json.Unmarshal(payload, &exchange) != nil || exchange.Token == "" || exchange.Challenge == "" ||
		!app.now().Before(time.Unix(exchange.Expires, 0)) {
		return nativeExchange{}, false, nil
	}
	return exchange, true, nil
}
