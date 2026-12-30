package service

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/domain/settingspreview"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func (svc *Service) CreateNamingSchemeFromSettingsPreview(ctx context.Context, request NamingSchemeFromPreview,
	load func(context.Context) (settingspreview.RadarrNaming, error),
) (NamingSchemeImport, error) {
	if load == nil {
		return NamingSchemeImport{}, problem(http.StatusServiceUnavailable, "source_unavailable", "The Radarr settings source is not configured.")
	}
	settings, err := load(ctx)
	switch {
	case errors.Is(err, settingspreview.ErrAuth):
		return NamingSchemeImport{}, problem(http.StatusBadGateway, "upstream_auth_failed", "The upstream rejected its configured credential.")
	case errors.Is(err, settingspreview.ErrUnsupportedVersion):
		return NamingSchemeImport{}, problem(http.StatusUnprocessableEntity, "unsupported_version", "This upstream version is outside the settings preview fixture versions.")
	case err != nil:
		return NamingSchemeImport{}, problem(http.StatusBadGateway, "source_unavailable", "The upstream settings service did not return a usable status.")
	}

	input, fields := mapRadarrNaming(request, settings)
	if slices.ContainsFunc(fields, func(field NamingFieldOutcome) bool { return field.Status == NamingFieldManual }) {
		return NamingSchemeImport{}, &Problem{
			Status: http.StatusUnprocessableEntity, Code: "naming_fields_manual",
			Detail: "Some Radarr settings need manual input or accepted defaults.", Fields: fields,
		}
	}
	scheme, err := svc.CreateScheme(ctx, input, &model.NamingPresetSource{
		Source: string(RadarrSettingsPreview), OriginHost: settings.OriginHost, AppVersion: settings.AppVersion,
		CapturedAt: time.Now().UTC().Format(time.RFC3339Nano),
	})
	return NamingSchemeImport{Scheme: scheme, Fields: fields}, err
}

func mapRadarrNaming(request NamingSchemeFromPreview, settings settingspreview.RadarrNaming) (NamingSchemeInput, []NamingFieldOutcome) {
	defaults := BuiltinMovieScheme()
	input := NamingSchemeInput{Name: request.Name, Templates: defaults.Templates, Options: defaults.Options}
	fields := make([]NamingFieldOutcome, 0, 5)
	report := func(target string, mapped bool) {
		status := NamingFieldMapped
		if !mapped {
			status = NamingFieldManual
			if request.AcceptDefaults != nil && *request.AcceptDefaults {
				status = NamingFieldDefaulted
			}
		}
		fields = append(fields, NamingFieldOutcome{Target: target, Status: status})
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
		input.Options.IllegalMode = NamingOptionsIllegalModeDelete
	}
	report(settingspreview.TargetReplaceIllegal, settings.ReplaceIllegal != nil)
	if settings.Colon != "" {
		input.Options.ColonMode = NamingOptionsColonMode(settings.Colon)
	}
	report(settingspreview.TargetColonReplacement, settings.Colon != "")
	return input, fields
}
