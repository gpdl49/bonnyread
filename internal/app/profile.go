package app

import (
	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformatcondition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/profilescore"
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
		item, err := qualityProfileBody(ctx, app.store.Catalog, row)
		if err != nil {
			return gen.QualityProfiles{}, err
		}
		body.Items = append(body.Items, item)
	}
	return body, nil
}

func (app *App) GetQualityProfile(ctx context.Context, id int64) (gen.QualityProfile, error) {
	row, err := movieQualityProfile(ctx, app.store.Catalog, id)
	if err != nil {
		return gen.QualityProfile{}, notFound(err, "Quality profile not found")
	}
	return qualityProfileBody(ctx, app.store.Catalog, row)
}

func movieQualityProfile(ctx context.Context, catalog *ent.Client, id int64) (*ent.QualityProfile, error) {
	return catalog.QualityProfile.Query().Where(qualityprofile.IDEQ(id), qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).Only(ctx)
}

func (app *App) CreateQualityProfile(ctx context.Context, input gen.QualityProfileInput) (gen.QualityProfile, error) {
	var body gen.QualityProfile
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := checkProfileInput(ctx, tx.Catalog, input); err != nil {
			return err
		}
		row, err := tx.Catalog.QualityProfile.Create().SetName(input.Name).SetDescription(valueOf(input.Description)).
			SetItems(profileItems(input.Items)).SetCutoff(input.Cutoff).SetUpgradesAllowed(input.UpgradesAllowed).
			SetMinCfScore(input.MinFormatScore).SetUpgradeUntilScore(input.UpgradeUntilScore).
			SetUpgradeScoreIncrement(input.UpgradeScoreIncrement).SetLanguage(profileLanguage(input.Language)).Save(ctx)
		if ent.IsConstraintError(err) {
			return problem(http.StatusConflict, "conflict", "A quality profile with this name already exists.")
		}
		if err != nil {
			return err
		}
		if err := setProfileScores(ctx, tx.Catalog, row.ID, input.FormatScores); err != nil {
			return err
		}
		if body, err = qualityProfileBody(ctx, tx.Catalog, row); err != nil {
			return err
		}
		return profileChanged(ctx, tx, audit, "quality_profile", row.ID, row.Name, "created")
	})
	return body, err
}

func (app *App) ReplaceQualityProfile(ctx context.Context, id int64, ifMatch string, input gen.QualityProfileInput) (gen.QualityProfile, error) {
	var body gen.QualityProfile
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := movieQualityProfile(ctx, tx.Catalog, id)
		if err != nil {
			return notFound(err, "Quality profile not found")
		}
		if ifMatch != httpapi.NamingETag(int(row.Version)) {
			return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not match the current quality profile version.")
		}
		if err := materialisedRow(row.PcdEntityID, "quality profile"); err != nil {
			return err
		}
		if err := checkProfileInput(ctx, tx.Catalog, input); err != nil {
			return err
		}
		row, err = row.Update().Where(qualityprofile.VersionEQ(row.Version)).SetName(input.Name).
			SetDescription(valueOf(input.Description)).SetItems(profileItems(input.Items)).SetCutoff(input.Cutoff).
			SetUpgradesAllowed(input.UpgradesAllowed).SetMinCfScore(input.MinFormatScore).
			SetUpgradeUntilScore(input.UpgradeUntilScore).SetUpgradeScoreIncrement(input.UpgradeScoreIncrement).
			SetLanguage(profileLanguage(input.Language)).AddVersion(1).Save(ctx)
		switch {
		case ent.IsConstraintError(err):
			return problem(http.StatusConflict, "conflict", "A quality profile with this name already exists.")
		case ent.IsNotFound(err):
			return problem(http.StatusPreconditionFailed, "precondition_failed", "The quality profile changed. Reload it and try again.")
		case err != nil:
			return err
		}
		if _, err := tx.Catalog.ProfileScore.Delete().Where(profilescore.QualityProfileIDEQ(id)).Exec(ctx); err != nil {
			return err
		}
		if err := setProfileScores(ctx, tx.Catalog, id, input.FormatScores); err != nil {
			return err
		}
		if body, err = qualityProfileBody(ctx, tx.Catalog, row); err != nil {
			return err
		}
		return profileChanged(ctx, tx, audit, "quality_profile", row.ID, row.Name, "updated")
	})
	return body, err
}

func (app *App) DeleteQualityProfile(ctx context.Context, id int64, ifMatch string) error {
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := movieQualityProfile(ctx, tx.Catalog, id)
		if err != nil {
			return notFound(err, "Quality profile not found")
		}
		if ifMatch != httpapi.NamingETag(int(row.Version)) {
			return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not match the current quality profile version.")
		}
		if err := materialisedRow(row.PcdEntityID, "quality profile"); err != nil {
			return err
		}
		linked, err := tx.Catalog.SlotProfile.Query().Where(slotprofile.QualityProfileIDEQ(id)).Exist(ctx)
		if err != nil {
			return err
		}
		if linked {
			return problem(http.StatusConflict, "profile_in_use", "A movie slot uses this profile. Link the slot to another profile first.")
		}
		if err := tx.Catalog.QualityProfile.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
		if err := projectMoviesUsingProfile(ctx, tx, id); err != nil {
			return err
		}
		return profileChanged(ctx, tx, audit, "quality_profile", id, row.Name, "deleted")
	})
}

func (app *App) ListCustomFormats(ctx context.Context) (gen.CustomFormats, error) {
	rows, err := app.store.Catalog.CustomFormat.Query().Order(ent.Asc(customformat.FieldName)).All(ctx)
	if err != nil {
		return gen.CustomFormats{}, err
	}
	body := gen.CustomFormats{Items: make([]gen.CustomFormat, 0, len(rows))}
	for _, row := range rows {
		item, err := customFormatBody(ctx, app.store.Catalog, row)
		if err != nil {
			return gen.CustomFormats{}, err
		}
		body.Items = append(body.Items, item)
	}
	return body, nil
}

func (app *App) GetCustomFormat(ctx context.Context, id int64) (gen.CustomFormat, error) {
	row, err := app.store.Catalog.CustomFormat.Get(ctx, id)
	if err != nil {
		return gen.CustomFormat{}, notFound(err, "Custom format not found")
	}
	return customFormatBody(ctx, app.store.Catalog, row)
}

func (app *App) CreateCustomFormat(ctx context.Context, input gen.CustomFormatInput) (gen.CustomFormat, error) {
	var body gen.CustomFormat
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := checkFormatInput(input); err != nil {
			return err
		}
		row, err := tx.Catalog.CustomFormat.Create().SetName(input.Name).SetDescription(valueOf(input.Description)).
			SetIncludeInRename(input.IncludeInRename).Save(ctx)
		if ent.IsConstraintError(err) {
			return problem(http.StatusConflict, "conflict", "A custom format with this name already exists.")
		}
		if err != nil {
			return err
		}
		if err := setFormatConditions(ctx, tx.Catalog, row.ID, input.Conditions); err != nil {
			return err
		}
		if body, err = customFormatBody(ctx, tx.Catalog, row); err != nil {
			return err
		}
		return profileChanged(ctx, tx, audit, "custom_format", row.ID, row.Name, "created")
	})
	return body, err
}

func (app *App) ReplaceCustomFormat(ctx context.Context, id int64, ifMatch string, input gen.CustomFormatInput) (gen.CustomFormat, error) {
	var body gen.CustomFormat
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.CustomFormat.Get(ctx, id)
		if err != nil {
			return notFound(err, "Custom format not found")
		}
		if ifMatch != httpapi.NamingETag(int(row.Version)) {
			return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not match the current custom format version.")
		}
		if err := materialisedRow(row.PcdEntityID, "custom format"); err != nil {
			return err
		}
		if err := checkFormatInput(input); err != nil {
			return err
		}
		row, err = row.Update().Where(customformat.VersionEQ(row.Version)).SetName(input.Name).
			SetDescription(valueOf(input.Description)).SetIncludeInRename(input.IncludeInRename).AddVersion(1).Save(ctx)
		switch {
		case ent.IsConstraintError(err):
			return problem(http.StatusConflict, "conflict", "A custom format with this name already exists.")
		case ent.IsNotFound(err):
			return problem(http.StatusPreconditionFailed, "precondition_failed", "The custom format changed. Reload it and try again.")
		case err != nil:
			return err
		}
		if _, err := tx.Catalog.CustomFormatCondition.Delete().Where(customformatcondition.CustomFormatIDEQ(id)).Exec(ctx); err != nil {
			return err
		}
		if err := setFormatConditions(ctx, tx.Catalog, id, input.Conditions); err != nil {
			return err
		}
		if body, err = customFormatBody(ctx, tx.Catalog, row); err != nil {
			return err
		}
		return profileChanged(ctx, tx, audit, "custom_format", row.ID, row.Name, "updated")
	})
	return body, err
}

func (app *App) DeleteCustomFormat(ctx context.Context, id int64, ifMatch string) error {
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.CustomFormat.Get(ctx, id)
		if err != nil {
			return notFound(err, "Custom format not found")
		}
		if ifMatch != httpapi.NamingETag(int(row.Version)) {
			return problem(http.StatusPreconditionFailed, "precondition_failed", "If-Match does not match the current custom format version.")
		}
		if err := materialisedRow(row.PcdEntityID, "custom format"); err != nil {
			return err
		}
		// Scores cascade; profiles that scored the format change too.
		var profiles []int64
		scores, err := tx.Catalog.ProfileScore.Query().Where(profilescore.CustomFormatIDEQ(id)).All(ctx)
		if err != nil {
			return err
		}
		for _, score := range scores {
			profiles = append(profiles, score.QualityProfileID)
		}
		if err := tx.Catalog.CustomFormat.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
		if len(profiles) > 0 {
			if err := tx.Catalog.QualityProfile.Update().Where(qualityprofile.IDIn(profiles...)).AddVersion(1).Exec(ctx); err != nil {
				return err
			}
		}
		return profileChanged(ctx, tx, audit, "custom_format", id, row.Name, "deleted")
	})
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

// profileChanged audits the write and publishes profiles.changed (PRF-087).
func profileChanged(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, kind string, id int64, name, action string) error {
	if err := audit.Record(identity.AuditRecord{Action: kind + "." + action, TargetType: kind, TargetID: fmt.Sprint(id),
		TargetName: name, Outcome: auditevent.OutcomeOk}); err != nil {
		return err
	}
	return tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{"type": "profiles.changed", "kind": kind, "id": id, "action": action})
}

func profileLanguage(language *string) string {
	value := strings.ToLower(strings.TrimSpace(valueOf(language)))
	if value == "any" {
		return ""
	}
	return value
}

func profileItems(items []gen.QualityProfileItem) []model.QualityProfileItem {
	out := make([]model.QualityProfileItem, 0, len(items))
	for _, item := range items {
		out = append(out, model.QualityProfileItem{Name: item.Name, Qualities: slices.Clone(item.Qualities), Allowed: item.Allowed})
	}
	return out
}

func evaluateItems(items []model.QualityProfileItem) []evaluate.Item {
	out := make([]evaluate.Item, 0, len(items))
	for _, item := range items {
		out = append(out, evaluate.Item{Name: item.Name, Qualities: item.Qualities, Allowed: item.Allowed})
	}
	return out
}

// materialisedRow rejects a local write of a row the PCD materialiser owns
// (07-profiles §3.16); it is changed through its profile entity.
func materialisedRow(entityID *int64, what string) error {
	if entityID == nil {
		return nil
	}
	return problem(http.StatusConflict, "profile_entity_unsupported",
		fmt.Sprintf("This %s comes from a linked profile database. Edit profile entity %d under Profile databases instead.", what, *entityID))
}

func invalidProfile(detail string) error {
	return problem(http.StatusUnprocessableEntity, "invalid_profile", detail)
}

func checkProfileInput(ctx context.Context, client *ent.Client, input gen.QualityProfileInput) error {
	language := profileLanguage(input.Language)
	if language != "" && language != "original" && !validLanguageCode(language) {
		return invalidProfile("The language must be an ISO 639 code, original or any.")
	}
	err := evaluate.Validate(evaluate.Profile{
		Name: input.Name, Items: evaluateItems(profileItems(input.Items)), Cutoff: input.Cutoff,
		UpgradesAllowed: input.UpgradesAllowed, MinFormatScore: input.MinFormatScore,
		UpgradeUntilScore: input.UpgradeUntilScore, UpgradeScoreIncrement: input.UpgradeScoreIncrement,
	})
	if errors.Is(err, evaluate.ErrInvalidProfile) {
		return invalidProfile(strings.TrimPrefix(err.Error(), evaluate.ErrInvalidProfile.Error()+": "))
	}
	if err != nil {
		return err
	}
	seen := map[int64]bool{}
	for _, score := range input.FormatScores {
		if seen[score.FormatId] {
			return invalidProfile(fmt.Sprintf("Custom format %d is scored twice.", score.FormatId))
		}
		seen[score.FormatId] = true
	}
	ids := make([]int64, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	found, err := client.CustomFormat.Query().Where(customformat.IDIn(ids...)).Count(ctx)
	if err != nil {
		return err
	}
	if found != len(ids) {
		return invalidProfile("A scored custom format does not exist.")
	}
	return nil
}

// validLanguageCode accepts ISO 639 codes with an optional region
// (EVL-035): "fr", "pt-br", "es-419".
func validLanguageCode(code string) bool {
	base, region, _ := strings.Cut(code, "-")
	if len(base) < 2 || len(base) > 3 || len(region) > 3 {
		return false
	}
	for _, r := range base + region {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func setProfileScores(ctx context.Context, client *ent.Client, profile int64, scores []gen.FormatScore) error {
	builders := make([]*ent.ProfileScoreCreate, 0, len(scores))
	for _, score := range scores {
		if score.Score == 0 {
			continue
		}
		builders = append(builders, client.ProfileScore.Create().SetQualityProfileID(profile).
			SetCustomFormatID(score.FormatId).SetDomain(anyDomain).SetScore(score.Score))
	}
	if len(builders) == 0 {
		return nil
	}
	return client.ProfileScore.CreateBulk(builders...).Exec(ctx)
}

func qualityProfileBody(ctx context.Context, client *ent.Client, row *ent.QualityProfile) (gen.QualityProfile, error) {
	scores, err := client.ProfileScore.Query().Where(profilescore.QualityProfileIDEQ(row.ID)).
		Order(ent.Asc(profilescore.FieldCustomFormatID)).All(ctx)
	if err != nil {
		return gen.QualityProfile{}, err
	}
	slots, err := client.SlotProfile.Query().Where(slotprofile.QualityProfileIDEQ(row.ID)).
		Order(ent.Asc(slotprofile.FieldSlot)).Select(slotprofile.FieldSlot).Strings(ctx)
	if err != nil {
		return gen.QualityProfile{}, err
	}
	body := gen.QualityProfile{
		Id: row.ID, Name: row.Name, Version: int(row.Version), Origin: gen.QualityProfileOrigin(row.Origin), ProfileEntityId: row.PcdEntityID,
		MediaKind: string(row.MediaKind), Family: gen.QualityProfileFamily(row.Family),
		Cutoff: row.Cutoff, UpgradesAllowed: row.UpgradesAllowed, MinFormatScore: row.MinCfScore,
		UpgradeUntilScore: row.UpgradeUntilScore, UpgradeScoreIncrement: row.UpgradeScoreIncrement,
		DelayProfileId: nullableOf(row.DelayProfileID),
		Items:          make([]gen.QualityProfileItem, 0, len(row.Items)), FormatScores: make([]gen.FormatScore, 0, len(scores)),
		Slots: append(make([]string, 0, len(slots)), slots...), CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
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
	for _, score := range scores {
		if score.Domain == anyDomain || score.Domain == "movie" {
			body.FormatScores = append(body.FormatScores, gen.FormatScore{FormatId: score.CustomFormatID, Score: score.Score})
		}
	}
	return body, nil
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

// checkFormatInput compiles the conditions with the shared engine
// (PRF-089); the error names the condition, never the pattern text.
func checkFormatInput(input gen.CustomFormatInput) error {
	if strings.TrimSpace(input.Name) == "" {
		return invalidFormat("The custom format has no name.")
	}
	names := map[string]bool{}
	conditions := make([]cond.Condition, 0, len(input.Conditions))
	for _, c := range input.Conditions {
		if names[c.Name] {
			return invalidFormat(fmt.Sprintf("Condition %q appears twice.", c.Name))
		}
		names[c.Name] = true
		conditions = append(conditions, conditionFromInput(c))
	}
	if _, err := cond.Compile(conditions, nil); err != nil {
		var compileErr *cond.Error
		if errors.As(err, &compileErr) {
			return invalidFormat(compileErr.Error())
		}
		return invalidFormat("A condition does not compile.")
	}
	return nil
}

func setFormatConditions(ctx context.Context, client *ent.Client, format int64, conditions []gen.CustomFormatCondition) error {
	builders := make([]*ent.CustomFormatConditionCreate, 0, len(conditions))
	for i, c := range conditions {
		builders = append(builders, client.CustomFormatCondition.Create().SetCustomFormatID(format).SetPosition(i).
			SetName(c.Name).SetType(string(c.Type)).SetDomain(anyDomain).SetNegate(c.Negate).SetRequired(c.Required).
			SetPayload(model.ConditionPayload{Patterns: valueOf(c.Patterns), Values: valueOf(c.Values), Except: valueOf(c.Except), Min: c.Min, Max: c.Max}))
	}
	return client.CustomFormatCondition.CreateBulk(builders...).Exec(ctx)
}

func formatConditions(ctx context.Context, client *ent.Client, format int64) ([]*ent.CustomFormatCondition, error) {
	return client.CustomFormatCondition.Query().Where(customformatcondition.CustomFormatIDEQ(format)).
		Order(ent.Asc(customformatcondition.FieldPosition)).All(ctx)
}

func customFormatBody(ctx context.Context, client *ent.Client, row *ent.CustomFormat) (gen.CustomFormat, error) {
	conditions, err := formatConditions(ctx, client, row.ID)
	if err != nil {
		return gen.CustomFormat{}, err
	}
	body := gen.CustomFormat{
		Id: row.ID, Name: row.Name, Version: int(row.Version), Origin: gen.CustomFormatOrigin(row.Origin), ProfileEntityId: row.PcdEntityID,
		IncludeInRename: row.IncludeInRename, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		Conditions: make([]gen.CustomFormatCondition, 0, len(conditions)),
	}
	if row.Description != "" {
		body.Description = &row.Description
	}
	for _, c := range conditions {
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
	return body, nil
}

func valueOf[T any](p *T) T {
	if p != nil {
		return *p
	}
	var zero T
	return zero
}
