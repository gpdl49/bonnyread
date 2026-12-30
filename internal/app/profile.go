package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/profiles"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/oapi-codegen/nullable"

	"context"
	"net/http"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
)

// Quality profiles, custom formats and slot links (07-profiles). Local rows
// use the effective-state shape PCD will materialise into; every score is
// stored in the "*" domain, which resolves for movies (PRF-082).

const anyDomain = "*"

func (app *App) ListQualities(context.Context) (gen.Qualities, error) {
	qualities := quality.Movie()
	body := gen.Qualities{Items: make([]gen.Quality, 0, len(qualities))}
	for _, q := range qualities {
		body.Items = append(body.Items, gen.Quality{Id: q.ID, Source: q.Source, Resolution: q.Resolution, Modifier: q.Modifier})
	}
	return body, nil
}

func (app *App) ListQualityProfiles(ctx context.Context, params gen.ListQualityProfilesParams) (gen.QualityProfiles, error) {
	kind := qualityprofile.MediaKindMovie
	if params.MediaKind != nil {
		kind = qualityprofile.MediaKind(*params.MediaKind) // movie or tv, by the pattern
	}
	rows, err := app.profileService().ListQualityProfiles(ctx, kind)
	if err != nil {
		return gen.QualityProfiles{}, err
	}
	body := gen.QualityProfiles{Items: make([]gen.QualityProfile, 0, len(rows))}
	for _, row := range rows {
		view, err := profiles.ReadQualityProfile(ctx, app.store.Catalog, row)
		if err != nil {
			return gen.QualityProfiles{}, err
		}
		body.Items = append(body.Items, httpapi.QualityProfileBody(view))
	}
	return body, nil
}

func (app *App) GetQualityProfile(ctx context.Context, id int64) (gen.QualityProfile, error) {
	row, err := profiles.MovieQualityProfile(ctx, app.store.Catalog, id)
	if err != nil {
		return gen.QualityProfile{}, notFound(err, "Quality profile not found")
	}
	view, err := profiles.ReadQualityProfile(ctx, app.store.Catalog, row)
	if err != nil {
		return gen.QualityProfile{}, err
	}
	return httpapi.QualityProfileBody(view), nil
}

func (app *App) ListCustomFormats(ctx context.Context) (gen.CustomFormats, error) {
	rows, err := app.profileService().ListCustomFormats(ctx)
	if err != nil {
		return gen.CustomFormats{}, err
	}
	body := gen.CustomFormats{Items: make([]gen.CustomFormat, 0, len(rows))}
	for _, row := range rows {
		view, err := profiles.ReadCustomFormat(ctx, app.store.Catalog, row)
		if err != nil {
			return gen.CustomFormats{}, err
		}
		body.Items = append(body.Items, httpapi.CustomFormatBody(view))
	}
	return body, nil
}

func (app *App) GetCustomFormat(ctx context.Context, id int64) (gen.CustomFormat, error) {
	row, err := app.store.Catalog.CustomFormat.Get(ctx, id)
	if err != nil {
		return gen.CustomFormat{}, notFound(err, "Custom format not found")
	}
	view, err := profiles.ReadCustomFormat(ctx, app.store.Catalog, row)
	if err != nil {
		return gen.CustomFormat{}, err
	}
	return httpapi.CustomFormatBody(view), nil
}

func (app *App) ListSlotProfiles(ctx context.Context) (gen.SlotProfiles, error) {
	rows, err := app.profileService().ListSlotProfiles(ctx)
	if err != nil {
		return gen.SlotProfiles{}, err
	}
	body := gen.SlotProfiles{Items: make([]gen.SlotProfile, 0, len(rows))}
	for _, row := range rows {
		body.Items = append(body.Items, gen.SlotProfile{Slot: row.Slot, ProfileId: row.QualityProfileID, ProfileName: row.Edges.QualityProfile.Name})
	}
	return body, nil
}

// ListTVSlotProfiles lists every TV slot definition with its default
// profile, if linked (PRF-084). SlotProfile rows of kind tv name the slot by
// its SlotDefinition id.
func (app *App) ListTVSlotProfiles(ctx context.Context) (gen.TVSlotProfiles, error) {
	definitions, linked, err := app.profileService().ListTVSlotProfiles(ctx)
	if err != nil {
		return gen.TVSlotProfiles{}, err
	}
	body := gen.TVSlotProfiles{Items: make([]gen.TVSlotProfile, 0, len(definitions))}
	for _, definition := range definitions {
		item := gen.TVSlotProfile{SlotDefinitionId: definition.ID, Slot: definition.Name,
			ProfileId: nullable.NewNullNullable[int64](), ProfileName: nullable.NewNullNullable[string]()}
		if profile := linked[definition.ID]; profile != nil {
			item.ProfileId, item.ProfileName = nullable.NewNullableWithValue(profile.ID), nullable.NewNullableWithValue(profile.Name)
		}
		body.Items = append(body.Items, item)
	}
	return body, nil
}

func invalidProfile(detail string) error {
	return problem(http.StatusUnprocessableEntity, "invalid_profile", detail)
}

func invalidFormat(detail string) error {
	return problem(http.StatusUnprocessableEntity, "invalid_custom_format", detail)
}

func (app *App) CreateQualityProfile(ctx context.Context, input gen.QualityProfileInput) (gen.QualityProfile, error) {
	view, err := app.profileService().CreateQualityProfile(ctx, httpapi.QualityProfileInput(input))
	if view.Row == nil {
		return gen.QualityProfile{}, httpapi.ProfileProblem(err)
	}
	return httpapi.QualityProfileBody(view), httpapi.ProfileProblem(err)
}

func (app *App) ReplaceQualityProfile(ctx context.Context, id int64, ifMatch string, input gen.QualityProfileInput) (gen.QualityProfile, error) {
	view, err := app.profileService().ReplaceQualityProfile(ctx, id, httpapi.ProfileVersionMatches(ifMatch), httpapi.QualityProfileInput(input))
	if view.Row == nil {
		return gen.QualityProfile{}, httpapi.ProfileProblem(err)
	}
	return httpapi.QualityProfileBody(view), httpapi.ProfileProblem(err)
}

func (app *App) DeleteQualityProfile(ctx context.Context, id int64, ifMatch string) error {
	return httpapi.ProfileProblem(app.profileService().DeleteQualityProfile(ctx, id, httpapi.ProfileVersionMatches(ifMatch), moviecatalog.ProjectUsingProfile))
}

func (app *App) CreateCustomFormat(ctx context.Context, input gen.CustomFormatInput) (gen.CustomFormat, error) {
	view, err := app.profileService().CreateCustomFormat(ctx, httpapi.CustomFormatInput(input))
	if view.Row == nil {
		return gen.CustomFormat{}, httpapi.ProfileProblem(err)
	}
	return httpapi.CustomFormatBody(view), httpapi.ProfileProblem(err)
}

func (app *App) ReplaceCustomFormat(ctx context.Context, id int64, ifMatch string, input gen.CustomFormatInput) (gen.CustomFormat, error) {
	view, err := app.profileService().ReplaceCustomFormat(ctx, id, httpapi.ProfileVersionMatches(ifMatch), httpapi.CustomFormatInput(input))
	if view.Row == nil {
		return gen.CustomFormat{}, httpapi.ProfileProblem(err)
	}
	return httpapi.CustomFormatBody(view), httpapi.ProfileProblem(err)
}

func (app *App) DeleteCustomFormat(ctx context.Context, id int64, ifMatch string) error {
	return httpapi.ProfileProblem(app.profileService().DeleteCustomFormat(ctx, id, httpapi.ProfileVersionMatches(ifMatch)))
}

func valueOf[T any](p *T) T {
	if p != nil {
		return *p
	}
	var zero T
	return zero
}

func (app *App) ReplaceSlotProfile(ctx context.Context, slot string, input gen.SlotProfileInput) (gen.SlotProfile, error) {
	row, err := app.profileService().ReplaceSlotProfile(ctx, slot, input.ProfileId, moviecatalog.ProjectSlot)
	if row == nil {
		return gen.SlotProfile{}, httpapi.ProfileProblem(err)
	}
	return gen.SlotProfile{Slot: slot, ProfileId: row.ID, ProfileName: row.Name}, httpapi.ProfileProblem(err)
}

func (app *App) ReplaceTVSlotProfile(ctx context.Context, id string, input gen.SlotProfileInput) (gen.TVSlotProfile, error) {
	view, err := app.profileService().ReplaceTVSlotProfile(ctx, id, input.ProfileId, app.projectTVProfile)
	if view.Definition == nil {
		return gen.TVSlotProfile{}, httpapi.ProfileProblem(err)
	}
	return gen.TVSlotProfile{SlotDefinitionId: id, Slot: view.Definition.Name, ProfileId: nullable.NewNullableWithValue(view.Profile.ID),
		ProfileName: nullable.NewNullableWithValue(view.Profile.Name)}, httpapi.ProfileProblem(err)
}
