package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/settingspreview"
)

// SettingsPreviewSource configures an upstream used only for settings preview.
type SettingsPreviewSource struct {
	Origin string
	Key    string
}

func (app *App) setupSettingsPreview(config Config) error {
	app.settingsPreview = make(settingspreview.Sources)
	for _, entry := range []struct {
		source settingspreview.Source
		config SettingsPreviewSource
	}{
		{settingspreview.Radarr, config.RadarrPreview},
		{settingspreview.Sonarr, config.SonarrPreview},
	} {
		if entry.config == (SettingsPreviewSource{}) {
			continue
		}
		client, err := settingspreview.New(entry.config.Origin, entry.config.Key)
		if err != nil {
			return fmt.Errorf("invalid %s settings preview configuration", entry.source)
		}
		app.settingsPreview[entry.source] = client
	}
	return nil
}

func (app *App) previewSettings(ctx context.Context, source gen.SettingsSource) (httpapi.Reply, error) {
	client := app.settingsPreview[settingspreview.Source(source)]
	if client == nil {
		return httpapi.Reply{}, problem(http.StatusServiceUnavailable, "source_unavailable", "This settings source is not configured.")
	}
	preview, err := client.Preview(ctx, settingspreview.Source(source))
	switch {
	case err == nil:
		return response(http.StatusOK, httpapi.SettingsPreviewToWire(preview))
	case errors.Is(err, settingspreview.ErrAuth):
		return httpapi.Reply{}, problem(http.StatusBadGateway, "upstream_auth_failed", "The upstream rejected its configured credential.")
	case errors.Is(err, settingspreview.ErrUnsupportedVersion):
		return httpapi.Reply{}, problem(http.StatusUnprocessableEntity, "unsupported_version", "This upstream version is outside the settings preview fixture versions.")
	default:
		return httpapi.Reply{}, problem(http.StatusBadGateway, "source_unavailable", "The upstream settings service did not return a usable status.")
	}
}
