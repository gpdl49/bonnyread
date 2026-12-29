package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
)

// metadataSources returns the source clients this server uses, in display
// order. TheXEM is not wired yet, so it is not listed.
func (app *App) metadataSources() map[projectkeys.Source]metadata.Source {
	sources := map[projectkeys.Source]metadata.Source{}
	if app.tvdb != nil {
		sources[projectkeys.TVDB] = app.tvdb
	}
	if app.tmdb != nil {
		sources[projectkeys.TMDb] = app.tmdb
	}
	return sources
}

// ListMetadataSources reports each source's attribution, credential origin,
// health and quota use (MET-093, MET-096). TMDb and TVDB have per-IP limits
// and no window budget (MET-080), so they report no quota.
func (app *App) ListMetadataSources(ctx context.Context) (gen.MetadataSources, error) {
	resolver := app.Credentials()
	clients := app.metadataSources()
	result := gen.MetadataSources{Sources: make([]gen.MetadataSourceInfo, 0, len(clients))}
	for _, key := range projectkeys.Sources {
		client, ok := clients[key]
		if !ok {
			continue
		}
		status, err := resolver.Status(ctx, key)
		if err != nil {
			return gen.MetadataSources{}, err
		}
		result.Sources = append(result.Sources, gen.MetadataSourceInfo{
			Source:      gen.MetadataCredentialSource(key),
			Attribution: attributionBody(client.Info().Attribution),
			KeyOrigin:   originBody(status.Origin),
			Health:      sourceHealth(status),
		})
	}
	return result, nil
}

func attributionBody(attribution metadata.Attribution) gen.MetadataSourceAttribution {
	body := gen.MetadataSourceAttribution{Name: attribution.Name, Url: attribution.URL, Notice: attribution.Notice,
		Placement: make([]gen.MetadataSourceAttributionPlacement, 0, len(attribution.Placement))}
	if attribution.LogoAsset != "" {
		logo := attribution.LogoAsset
		body.LogoAsset = &logo
	}
	for _, placement := range attribution.Placement {
		body.Placement = append(body.Placement, gen.MetadataSourceAttributionPlacement(placement))
	}
	return body
}

// sourceHealth mirrors metadataSourceCheck: no credential disables the
// source, and a rejected credential in use degrades it (MET-098).
func sourceHealth(status credentials.Status) gen.MetadataSourceInfoHealth {
	switch {
	case status.Origin == credentials.OriginNone:
		return gen.MetadataSourceInfoHealthDisabled
	case status.Validation == credentials.ValidationInvalid:
		return gen.MetadataSourceInfoHealthDegraded
	}
	return gen.MetadataSourceInfoHealthOk
}
