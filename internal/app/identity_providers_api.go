package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
)

func (app *App) ForwardAuthPolicy() identity.ForwardAuthPolicy {
	return app.federation.ForwardAuthPolicy()
}

func (app *App) StartOIDC(ctx context.Context, slug string) (identity.OIDCStart, error) {
	value, err := app.federation.StartOIDC(ctx, slug)
	return value, httpapi.IdentityProblem(err)
}

func (app *App) CompleteOIDC(ctx context.Context, slug, cookie string, params gen.CompleteOidcSignInParams) (identity.LoginSession, error) {
	value, err := app.federation.CompleteOIDC(ctx, slug, cookie, httpapi.OIDCCallbackFromWire(params))
	return value, httpapi.IdentityProblem(err)
}

func (app *App) EndSessionURL(ctx context.Context, token string) string {
	return app.federation.EndSessionURL(ctx, token)
}

func (app *App) ListOIDCProviders(ctx context.Context) (gen.OidcProviders, error) {
	value, err := app.federation.ListOIDCProviders(ctx)
	return httpapi.OIDCProvidersToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) CreateOIDCProvider(ctx context.Context, input gen.OidcProviderInput) (gen.OidcProvider, error) {
	value, err := app.federation.CreateOIDCProvider(ctx, httpapi.OIDCProviderInputFromWire(input))
	return httpapi.OIDCProviderToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) ReplaceOIDCProvider(ctx context.Context, id string, input gen.OidcProviderInput) (gen.OidcProvider, error) {
	value, err := app.federation.ReplaceOIDCProvider(ctx, id, httpapi.OIDCProviderInputFromWire(input))
	return httpapi.OIDCProviderToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) DeleteOIDCProvider(ctx context.Context, id string) error {
	return httpapi.IdentityProblem(app.federation.DeleteOIDCProvider(ctx, id))
}

func (app *App) AuthenticateForwardAuth(ctx context.Context, assertion identity.ForwardAuthAssertion) (access.Principal, error) {
	value, err := app.federation.AuthenticateForwardAuth(ctx, assertion)
	return value, httpapi.IdentityProblem(err)
}

func (app *App) GetForwardAuthSettings(ctx context.Context) (gen.ForwardAuthSettings, error) {
	value, err := app.federation.GetForwardAuthSettings(ctx)
	return httpapi.ForwardAuthSettingsToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) ReplaceForwardAuthSettings(ctx context.Context, input gen.ForwardAuthSettingsInput) (gen.ForwardAuthSettings, error) {
	value, err := app.federation.ReplaceForwardAuthSettings(ctx, httpapi.ForwardAuthSettingsInputFromWire(input))
	return httpapi.ForwardAuthSettingsToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) SignInWithMediaServer(ctx context.Context, id string, input gen.MediaServerSignIn) (identity.LoginSession, error) {
	value, err := app.federation.SignInWithMediaServer(ctx, id, httpapi.MediaServerSignInFromWire(input))
	return value, httpapi.IdentityProblem(err)
}

func (app *App) LinkMediaServer(ctx context.Context, id string, input gen.MediaServerSignIn) error {
	return httpapi.IdentityProblem(app.federation.LinkMediaServer(ctx, id, httpapi.MediaServerSignInFromWire(input)))
}

func (app *App) ListMediaServers(ctx context.Context) (gen.MediaServers, error) {
	value, err := app.federation.ListMediaServers(ctx)
	return httpapi.MediaServersToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) CreateMediaServer(ctx context.Context, input gen.MediaServerInput) (gen.MediaServer, error) {
	value, err := app.federation.CreateMediaServer(ctx, httpapi.MediaServerInputFromWire(input))
	return httpapi.MediaServerToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) ReplaceMediaServer(ctx context.Context, id string, input gen.MediaServerInput) (gen.MediaServer, error) {
	value, err := app.federation.ReplaceMediaServer(ctx, id, httpapi.MediaServerInputFromWire(input))
	return httpapi.MediaServerToWire(value), httpapi.IdentityProblem(err)
}

func (app *App) DeleteMediaServer(ctx context.Context, id string) error {
	return httpapi.IdentityProblem(app.federation.DeleteMediaServer(ctx, id))
}
