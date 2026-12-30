package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
)

func (app *App) serverMeta(ctx context.Context) (map[string]any, error) {
	complete, err := app.localSignIn.HasOwner(ctx)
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
	return httpapi.IdentityMeta(app.ServerID(), BuildVersion, MinClientAPIVersion, complete, providers, servers), nil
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
