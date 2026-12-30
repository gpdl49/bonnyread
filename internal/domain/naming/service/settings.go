package app

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/domain/settingspreview"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func (app *App) CreateNamingSchemeFromSettingsPreview(ctx context.Context, request gen.NamingSchemeFromPreview) (gen.NamingSchemeImport, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	client := app.settingsPreview[gen.Radarr]
	if client == nil {
		return gen.NamingSchemeImport{}, problem(http.StatusServiceUnavailable, "source_unavailable", "The Radarr settings source is not configured.")
	}
	settings, err := client.PreviewRadarrNaming(ctx)
	switch {
	case errors.Is(err, settingspreview.ErrAuth):
		return gen.NamingSchemeImport{}, problem(http.StatusBadGateway, "upstream_auth_failed", "The upstream rejected its configured credential.")
	case errors.Is(err, settingspreview.ErrUnsupportedVersion):
		return gen.NamingSchemeImport{}, problem(http.StatusUnprocessableEntity, "unsupported_version", "This upstream version is outside the settings preview fixture versions.")
	case err != nil:
		return gen.NamingSchemeImport{}, problem(http.StatusBadGateway, "source_unavailable", "The upstream settings service did not return a usable status.")
	}

	input, fields := mapRadarrNaming(request, settings)
	if slices.ContainsFunc(fields, func(field gen.NamingFieldOutcome) bool { return field.Status == gen.NamingFieldManual }) {
		return gen.NamingSchemeImport{}, &httpapi.Problem{
			Status: http.StatusUnprocessableEntity, Code: "naming_fields_manual",
			Detail: "Some Radarr settings need manual input or accepted defaults.", Fields: fields,
		}
	}
	scheme, err := app.createNamingScheme(ctx, input, &model.NamingPresetSource{
		Source: string(gen.RadarrSettingsPreview), OriginHost: settings.OriginHost, AppVersion: settings.AppVersion,
		CapturedAt: time.Now().UTC().Format(time.RFC3339Nano),
	})
	return gen.NamingSchemeImport{Scheme: scheme, Fields: fields}, err
}

func mapRadarrNaming(request gen.NamingSchemeFromPreview, settings settingspreview.RadarrNaming) (gen.NamingSchemeInput, []gen.NamingFieldOutcome) {
	defaults := builtinMovieScheme()
	input := gen.NamingSchemeInput{Name: request.Name, Templates: defaults.Templates, Options: defaults.Options}
	fields := make([]gen.NamingFieldOutcome, 0, 5)
	report := func(target string, mapped bool) {
		status := gen.NamingFieldMapped
		if !mapped {
			status = gen.NamingFieldManual
			if request.AcceptDefaults != nil && *request.AcceptDefaults {
				status = gen.NamingFieldDefaulted
			}
		}
		fields = append(fields, gen.NamingFieldOutcome{Target: target, Status: status})
	}
	for _, field := range []struct {
		target string
		value  *string
		slot   naming.Slot
		dst    *string
	}{
		{settingspreview.TargetMovieFolder, settings.MovieFolderFormat, naming.SlotContainerFolder, &input.Templates.ContainerFolder},
		{settingspreview.TargetMovieFile, settings.StandardMovieFormat, naming.SlotFile, &input.Templates.File},
	} {
		mapped := field.value != nil && !naming.HasErrors(naming.Validate(*field.value, field.slot))
		if mapped {
			*field.dst = *field.value
		}
		report(field.target, mapped)
	}
	if settings.RenameMovies != nil {
		input.Options.Rename = *settings.RenameMovies
	}
	report(settingspreview.TargetRenameMovies, settings.RenameMovies != nil)
	if settings.ReplaceIllegal != nil && !*settings.ReplaceIllegal {
		input.Options.IllegalMode = gen.NamingOptionsIllegalModeDelete
	}
	report(settingspreview.TargetReplaceIllegal, settings.ReplaceIllegal != nil)
	if settings.Colon != "" {
		input.Options.ColonMode = gen.NamingOptionsColonMode(settings.Colon)
	}
	report(settingspreview.TargetColonReplacement, settings.Colon != "")
	return input, fields
}
