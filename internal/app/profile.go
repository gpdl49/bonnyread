package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/profiles"
	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"context"
	"net/http"
	"slices"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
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
	rows, err := app.store.Catalog.QualityProfile.Query().Where(qualityprofile.MediaKindEQ(kind)).
		Order(ent.Asc(qualityprofile.FieldName)).All(ctx)
	if err != nil {
		return gen.QualityProfiles{}, err
	}
	body := gen.QualityProfiles{Items: make([]gen.QualityProfile, 0, len(rows))}
	for _, row := range rows {
		view, err := profiles.ReadQualityProfile(ctx, app.store.Catalog, row)
		if err != nil {
			return gen.QualityProfiles{}, err
		}
		body.Items = append(body.Items, qualityProfileBody(view))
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
	return qualityProfileBody(view), nil
}

func (app *App) ListCustomFormats(ctx context.Context) (gen.CustomFormats, error) {
	rows, err := app.store.Catalog.CustomFormat.Query().Order(ent.Asc(customformat.FieldName)).All(ctx)
	if err != nil {
		return gen.CustomFormats{}, err
	}
	body := gen.CustomFormats{Items: make([]gen.CustomFormat, 0, len(rows))}
	for _, row := range rows {
		view, err := profiles.ReadCustomFormat(ctx, app.store.Catalog, row)
		if err != nil {
			return gen.CustomFormats{}, err
		}
		body.Items = append(body.Items, customFormatBody(view))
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
	return customFormatBody(view), nil
}

func (app *App) ListSlotProfiles(ctx context.Context) (gen.SlotProfiles, error) {
	rows, err := app.store.Catalog.SlotProfile.Query().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindMovie)).
		WithQualityProfile().Order(ent.Asc(slotprofile.FieldSlot)).All(ctx)
	if err != nil {
		return gen.SlotProfiles{}, err
	}
	body := gen.SlotProfiles{Items: make([]gen.SlotProfile, 0, len(rows))}
	for _, row := range rows {
		body.Items = append(body.Items, gen.SlotProfile{Slot: row.Slot, ProfileId: row.QualityProfileID, ProfileName: row.Edges.QualityProfile.Name})
	}
	return body, nil
}

func (app *App) ReplaceSlotProfile(ctx context.Context, slot string, input gen.SlotProfileInput) (gen.SlotProfile, error) {
	var body gen.SlotProfile
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if !libraryadoption.ValidSlot(slot) {
			return problem(http.StatusNotFound, "not_found", "Movie slot not found")
		}
		profile, err := tx.Catalog.QualityProfile.Get(ctx, input.ProfileId)
		if ent.IsNotFound(err) {
			return problem(http.StatusUnprocessableEntity, "invalid_profile", "The quality profile does not exist.")
		}
		if err != nil {
			return err
		}
		if profile.MediaKind != qualityprofile.MediaKindMovie {
			return problem(http.StatusUnprocessableEntity, "invalid_profile", "The profile is not a movie profile.")
		}
		updated, err := tx.Catalog.SlotProfile.Update().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindMovie), slotprofile.SlotEQ(slot)).
			SetQualityProfileID(profile.ID).SetUpdatedAt(time.Now().UTC()).Save(ctx)
		if err != nil {
			return err
		}
		if updated == 0 {
			if err := tx.Catalog.SlotProfile.Create().SetMediaKind(slotprofile.MediaKindMovie).SetSlot(slot).
				SetQualityProfileID(profile.ID).Exec(ctx); err != nil {
				return err
			}
		}
		if err := projectMovieSlot(ctx, tx, slot); err != nil {
			return err
		}
		body = gen.SlotProfile{Slot: slot, ProfileId: profile.ID, ProfileName: profile.Name}
		if err := audit.Record(identity.AuditRecord{Action: "slot_profile.updated", TargetType: "slot_profile", TargetID: "movie:" + slot,
			TargetName: slot, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"after": map[string]any{"profileId": profile.ID}}}); err != nil {
			return err
		}
		return tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{"type": "profiles.changed", "slot": slot, "profileIds": []int64{profile.ID}})
	})
	return body, err
}

// ListTVSlotProfiles lists every TV slot definition with its default
// profile, if linked (PRF-084). SlotProfile rows of kind tv name the slot by
// its SlotDefinition id.
func (app *App) ListTVSlotProfiles(ctx context.Context) (gen.TVSlotProfiles, error) {
	definitions, err := app.store.Catalog.SlotDefinition.Query().Where(slotdefinition.MediaKindEQ(slotdefinition.MediaKindTv)).
		Order(ent.Asc(slotdefinition.FieldPosition), ent.Asc(slotdefinition.FieldID)).All(ctx)
	if err != nil {
		return gen.TVSlotProfiles{}, err
	}
	links, err := app.store.Catalog.SlotProfile.Query().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindTv)).WithQualityProfile().All(ctx)
	if err != nil {
		return gen.TVSlotProfiles{}, err
	}
	linked := make(map[string]*ent.QualityProfile, len(links))
	for _, link := range links {
		linked[link.Slot] = link.Edges.QualityProfile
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

// ReplaceTVSlotProfile sets a TV slot's default profile and moves the
// slot's series placements to it.
func (app *App) ReplaceTVSlotProfile(ctx context.Context, slotDefinitionID string, input gen.SlotProfileInput) (gen.TVSlotProfile, error) {
	var body gen.TVSlotProfile
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		definition, err := tx.Catalog.SlotDefinition.Get(ctx, slotDefinitionID)
		if ent.IsNotFound(err) || (err == nil && definition.MediaKind != slotdefinition.MediaKindTv) {
			return problem(http.StatusNotFound, "not_found", "TV slot not found")
		}
		if err != nil {
			return err
		}
		profile, err := tx.Catalog.QualityProfile.Get(ctx, input.ProfileId)
		if ent.IsNotFound(err) {
			return problem(http.StatusUnprocessableEntity, "invalid_profile", "The quality profile does not exist.")
		}
		if err != nil {
			return err
		}
		if profile.MediaKind != qualityprofile.MediaKindTv {
			return problem(http.StatusUnprocessableEntity, "invalid_profile", "The profile is not a TV profile.")
		}
		updated, err := tx.Catalog.SlotProfile.Update().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindTv), slotprofile.SlotEQ(slotDefinitionID)).
			SetQualityProfileID(profile.ID).SetUpdatedAt(time.Now().UTC()).Save(ctx)
		if err != nil {
			return err
		}
		if updated == 0 {
			if err := tx.Catalog.SlotProfile.Create().SetMediaKind(slotprofile.MediaKindTv).SetSlot(slotDefinitionID).
				SetQualityProfileID(profile.ID).Exec(ctx); err != nil {
				return err
			}
		}
		if err := tx.Catalog.TitleSlot.Update().Where(titleslot.SlotDefinitionIDEQ(slotDefinitionID)).
			SetQualityProfileID(profile.ID).Exec(ctx); err != nil {
			return err
		}
		// Holds of the slot are re-evaluated under the new profile (EVL-079).
		if err := app.resolveTVHolds(ctx, tx, tx.Catalog.PendingGrab.Query().Where(pendinggrab.SlotEQ(slotDefinitionID))); err != nil {
			return err
		}
		body = gen.TVSlotProfile{SlotDefinitionId: slotDefinitionID, Slot: definition.Name, ProfileId: nullable.NewNullableWithValue(profile.ID), ProfileName: nullable.NewNullableWithValue(profile.Name)}
		if err := audit.Record(identity.AuditRecord{Action: "slot_profile.updated", TargetType: "slot_profile", TargetID: "tv:" + slotDefinitionID,
			TargetName: definition.Name, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"after": map[string]any{"profileId": profile.ID}}}); err != nil {
			return err
		}
		return tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{"type": "profiles.changed", "slotDefinitionId": slotDefinitionID, "profileIds": []int64{profile.ID}})
	})
	return body, err
}

func profileItems(items []gen.QualityProfileItem) []model.QualityProfileItem {
	out := make([]model.QualityProfileItem, 0, len(items))
	for _, item := range items {
		out = append(out, model.QualityProfileItem{Name: item.Name, Qualities: slices.Clone(item.Qualities), Allowed: item.Allowed})
	}
	return out
}

func invalidProfile(detail string) error {
	return problem(http.StatusUnprocessableEntity, "invalid_profile", detail)
}

func invalidFormat(detail string) error {
	return problem(http.StatusUnprocessableEntity, "invalid_custom_format", detail)
}

func conditionFromInput(input gen.CustomFormatCondition) cond.Condition {
	return cond.Condition{
		Name: input.Name, Type: cond.Type(input.Type), Negate: input.Negate, Required: input.Required,
		Patterns: valueOf(input.Patterns), Values: valueOf(input.Values), Except: valueOf(input.Except),
		Min: input.Min, Max: input.Max,
	}
}

func valueOf[T any](p *T) T {
	if p != nil {
		return *p
	}
	var zero T
	return zero
}

func qualityProfileBody(view profiles.QualityProfileView) gen.QualityProfile {
	row := view.Row

	body := gen.QualityProfile{
		Id: row.ID, Name: row.Name, Version: int(row.Version), Origin: gen.QualityProfileOrigin(row.Origin), ProfileEntityId: row.PcdEntityID,
		MediaKind: string(row.MediaKind), Family: gen.QualityProfileFamily(row.Family),
		Cutoff: row.Cutoff, UpgradesAllowed: row.UpgradesAllowed, MinFormatScore: row.MinCfScore,
		UpgradeUntilScore: row.UpgradeUntilScore, UpgradeScoreIncrement: row.UpgradeScoreIncrement,
		DelayProfileId: nullableOf(row.DelayProfileID),
		Items:          make([]gen.QualityProfileItem, 0, len(row.Items)), FormatScores: make([]gen.FormatScore, 0, len(view.Scores)),
		Slots: append(make([]string, 0, len(view.Slots)), view.Slots...), CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	if row.Description != "" {
		body.Description = &row.Description
	}
	if row.Language != "" {
		body.Language = &row.Language
	}
	for _, item := range row.Items {
		body.Items = append(body.Items, gen.QualityProfileItem{Name: item.Name, Qualities: slices.Clone(item.Qualities), Allowed: item.Allowed})
	}
	for _, score := range view.Scores {
		if score.Domain == anyDomain || score.Domain == "movie" {
			body.FormatScores = append(body.FormatScores, gen.FormatScore{FormatId: score.CustomFormatID, Score: score.Score})
		}
	}
	return body
}

func customFormatBody(view profiles.CustomFormatView) gen.CustomFormat {
	row := view.Row

	body := gen.CustomFormat{
		Id: row.ID, Name: row.Name, Version: int(row.Version), Origin: gen.CustomFormatOrigin(row.Origin), ProfileEntityId: row.PcdEntityID,
		IncludeInRename: row.IncludeInRename, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		Conditions: make([]gen.CustomFormatCondition, 0, len(view.Conditions)),
	}
	if row.Description != "" {
		body.Description = &row.Description
	}
	for _, c := range view.Conditions {
		item := gen.CustomFormatCondition{Name: c.Name, Type: gen.CustomFormatConditionType(c.Type), Negate: c.Negate,
			Required: c.Required, Min: c.Payload.Min, Max: c.Payload.Max}
		if len(c.Payload.Patterns) > 0 {
			item.Patterns = &c.Payload.Patterns
		}
		if len(c.Payload.Values) > 0 {
			item.Values = &c.Payload.Values
		}
		if c.Payload.Except {
			item.Except = &c.Payload.Except
		}
		body.Conditions = append(body.Conditions, item)
	}
	return body
}

func (app *App) CreateQualityProfile(ctx context.Context, input gen.QualityProfileInput) (gen.QualityProfile, error) {
	view, err := app.profileService().CreateQualityProfile(ctx, qualityProfileInput(input))
	if view.Row == nil {
		return gen.QualityProfile{}, httpapi.ProfileProblem(err)
	}
	return qualityProfileBody(view), httpapi.ProfileProblem(err)
}

func (app *App) ReplaceQualityProfile(ctx context.Context, id int64, ifMatch string, input gen.QualityProfileInput) (gen.QualityProfile, error) {
	view, err := app.profileService().ReplaceQualityProfile(ctx, id, profileVersionMatches(ifMatch), qualityProfileInput(input))
	if view.Row == nil {
		return gen.QualityProfile{}, httpapi.ProfileProblem(err)
	}
	return qualityProfileBody(view), httpapi.ProfileProblem(err)
}

func (app *App) DeleteQualityProfile(ctx context.Context, id int64, ifMatch string) error {
	return httpapi.ProfileProblem(app.profileService().DeleteQualityProfile(ctx, id, profileVersionMatches(ifMatch), projectMoviesUsingProfile))
}

func (app *App) CreateCustomFormat(ctx context.Context, input gen.CustomFormatInput) (gen.CustomFormat, error) {
	view, err := app.profileService().CreateCustomFormat(ctx, customFormatInput(input))
	if view.Row == nil {
		return gen.CustomFormat{}, httpapi.ProfileProblem(err)
	}
	return customFormatBody(view), httpapi.ProfileProblem(err)
}

func (app *App) ReplaceCustomFormat(ctx context.Context, id int64, ifMatch string, input gen.CustomFormatInput) (gen.CustomFormat, error) {
	view, err := app.profileService().ReplaceCustomFormat(ctx, id, profileVersionMatches(ifMatch), customFormatInput(input))
	if view.Row == nil {
		return gen.CustomFormat{}, httpapi.ProfileProblem(err)
	}
	return customFormatBody(view), httpapi.ProfileProblem(err)
}

func (app *App) DeleteCustomFormat(ctx context.Context, id int64, ifMatch string) error {
	return httpapi.ProfileProblem(app.profileService().DeleteCustomFormat(ctx, id, profileVersionMatches(ifMatch)))
}

func profileVersionMatches(ifMatch string) func(int) bool {
	return func(version int) bool { return ifMatch == httpapi.NamingETag(version) }
}

func qualityProfileInput(input gen.QualityProfileInput) profiles.QualityProfileInput {
	scores := make([]evaluation.DraftScore, 0, len(input.FormatScores))
	for _, score := range input.FormatScores {
		scores = append(scores, evaluation.DraftScore{FormatID: score.FormatId, Score: score.Score})
	}
	return profiles.QualityProfileInput{Name: input.Name, Description: input.Description, Language: input.Language,
		Items: profileItems(input.Items), Cutoff: input.Cutoff, UpgradesAllowed: input.UpgradesAllowed,
		MinFormatScore: input.MinFormatScore, UpgradeUntilScore: input.UpgradeUntilScore,
		UpgradeScoreIncrement: input.UpgradeScoreIncrement, FormatScores: scores}
}

func customFormatInput(input gen.CustomFormatInput) profiles.CustomFormatInput {
	conditions := make([]cond.Condition, 0, len(input.Conditions))
	for _, condition := range input.Conditions {
		conditions = append(conditions, conditionFromInput(condition))
	}
	return profiles.CustomFormatInput{Name: input.Name, Description: input.Description, IncludeInRename: input.IncludeInRename, Conditions: conditions}
}
