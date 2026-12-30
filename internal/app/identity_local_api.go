package app

import (
	"context"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
)

var _ httpapi.NativeSignInBackend = (*App)(nil)
var _ httpapi.LocalPairingBackend = (*App)(nil)

func (app *App) ClaimSetup(ctx context.Context, secret string) (string, time.Time, error) {
	token, expires, err := app.localSignIn.ClaimSetup(ctx, secret)
	return token, expires, httpapi.IdentityProblem(err)
}

func (app *App) CompleteSetup(ctx context.Context, token, username, password string) (identity.LoginSession, error) {
	value, err := app.localSignIn.CompleteSetup(ctx, token, username, password)
	return value, httpapi.IdentityProblem(err)
}

func (app *App) StartNativeOIDC(ctx context.Context, slug, redirect, challenge string) (identity.OIDCStart, error) {
	value, err := app.localSignIn.StartNativeOIDC(ctx, slug, redirect, challenge)
	return value, httpapi.IdentityProblem(err)
}

func (app *App) NativeOIDCRedirect(ctx context.Context, cookie string) (string, string) {
	return app.localSignIn.NativeOIDCRedirect(ctx, cookie)
}

func (app *App) NativeDevice(ctx context.Context, token, device, method string) (string, error) {
	value, err := app.localSignIn.NativeDevice(ctx, token, device, method)
	return value, httpapi.IdentityProblem(err)
}

func (app *App) NativeExchangeCode(ctx context.Context, token, challenge string) (string, error) {
	value, err := app.localSignIn.NativeExchangeCode(ctx, token, challenge)
	return value, httpapi.IdentityProblem(err)
}

func (app *App) NativeExchange(ctx context.Context, code, verifier, device string) (string, error) {
	value, err := app.localSignIn.NativeExchange(ctx, code, verifier, device)
	return value, httpapi.IdentityProblem(err)
}

func (app *App) AuditLocalPeerDenied(ctx context.Context) error {
	return app.localSignIn.AuditLocalPeerDenied(ctx)
}

func (app *App) AuditOwnerResetPeerDenied(ctx context.Context) error {
	ctx, cancel := callContext(ctx)
	defer cancel()
	return app.credentials.AuditOwnerResetPeerDenied(ctx)
}

func (app *App) ResetOwnerPassword(ctx context.Context, username, password string) (identity.OwnerPasswordResetResult, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	return app.credentials.ResetOwnerPassword(ctx, username, password)
}

func (app *App) BeginLocalPair(ctx context.Context, device identity.LocalDevice) (identity.LocalPairResult, error) {
	value, err := app.localSignIn.BeginLocalPair(ctx, device)
	return value, httpapi.IdentityProblem(err)
}

func (app *App) CompleteLocalPair(ctx context.Context, input identity.LocalPairComplete) (identity.LocalPairResult, error) {
	value, err := app.localSignIn.CompleteLocalPair(ctx, input)
	return value, httpapi.IdentityProblem(err)
}

func (app *App) CreatePairingSecret(ctx context.Context, input gen.PairingSecretInput) (gen.PairingSecret, error) {
	value, err := app.localSignIn.CreatePairingSecret(ctx, identity.PairingSecretInput(input))
	if err != nil {
		return gen.PairingSecret{}, httpapi.IdentityProblem(err)
	}
	serverID := app.ServerID()
	urls, fingerprint := app.reachableURLs()
	return httpapi.PairingSecretToWire(value, serverID, urls, fingerprint), nil
}

func (app *App) ClaimPairing(ctx context.Context, input gen.PairingClaim) (string, error) {
	value, err := app.localSignIn.ClaimPairing(ctx, identity.PairingClaim{
		Code: input.Code, Secret: input.Secret, Device: identity.LocalDevice(input.Device),
	})
	return value, httpapi.IdentityProblem(err)
}

func (app *App) StartTOTPEnrolment(ctx context.Context) (gen.TotpEnrolment, error) {
	value, err := app.credentials.StartTOTPEnrolment(ctx)
	return httpapi.TOTPEnrolmentToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) ConfirmTOTPEnrolment(ctx context.Context, code string) ([]string, error) {
	codes, err := app.credentials.ConfirmTOTPEnrolment(ctx, code)
	return codes, httpapi.IdentityProblem(err)
}

func (app *App) DisableTOTP(ctx context.Context, code, recoveryCode string) error {
	return httpapi.IdentityProblem(app.credentials.DisableTOTP(ctx, code, recoveryCode))
}

func (app *App) RegenerateRecoveryCodes(ctx context.Context, code string) ([]string, error) {
	codes, err := app.credentials.RegenerateRecoveryCodes(ctx, code)
	return codes, httpapi.IdentityProblem(err)
}

func (app *App) GetLanAccess(ctx context.Context) (gen.LanAccess, error) {
	status, err := app.localSignIn.GetLanAccess(ctx)
	if err != nil {
		return gen.LanAccess{}, httpapi.IdentityProblem(err)
	}
	return httpapi.LANAccessToWire(status), nil
}

func (app *App) ReplaceLanAccess(ctx context.Context, input gen.LanAccessInput) (gen.LanAccess, error) {
	status, err := app.localSignIn.ReplaceLanAccess(ctx, input.Enabled)
	if err != nil {
		return gen.LanAccess{}, httpapi.IdentityProblem(err)
	}
	return httpapi.LANAccessToWire(status), nil
}
