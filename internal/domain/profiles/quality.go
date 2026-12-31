package profiles

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformatcondition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/profilescore"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func (app *Service) CreateQualityProfile(ctx context.Context, input QualityProfileInput) (QualityProfileView, error) {
	var body QualityProfileView
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := CheckProfileInput(ctx, tx.Catalog, input); err != nil {
			return err
		}
		row, err := tx.Catalog.QualityProfile.Create().SetName(input.Name).SetDescription(valueOf(input.Description)).
			SetItems(input.Items).SetCutoff(input.Cutoff).SetUpgradesAllowed(input.UpgradesAllowed).
			SetMinCfScore(input.MinFormatScore).SetUpgradeUntilScore(input.UpgradeUntilScore).
			SetUpgradeScoreIncrement(input.UpgradeScoreIncrement).SetLanguage(ProfileLanguage(input.Language)).Save(ctx)
		if ent.IsConstraintError(err) {
			return profileError("conflict", "A quality profile with this name already exists.")
		}
		if err != nil {
			return err
		}
		if err := setProfileScores(ctx, tx.Catalog, row.ID, input.FormatScores); err != nil {
			return err
		}
		if body, err = ReadQualityProfile(ctx, tx.Catalog, row); err != nil {
			return err
		}
		return ProfileChanged(ctx, tx, audit, "quality_profile", row.ID, row.Name, "created")
	})
	return body, err
}

func (app *Service) ReplaceQualityProfile(ctx context.Context, id int64, matchesVersion func(int) bool, input QualityProfileInput) (QualityProfileView, error) {
	var body QualityProfileView
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := MovieQualityProfile(ctx, tx.Catalog, id)
		if err != nil {
			return notFound(err, "Quality profile not found")
		}
		if !matchesVersion(int(row.Version)) {
			return profileError("precondition_failed", "If-Match does not match the current quality profile version.")
		}
		if err := CheckLocalRow(row.PcdEntityID, "quality profile"); err != nil {
			return err
		}
		if err := CheckProfileInput(ctx, tx.Catalog, input); err != nil {
			return err
		}
		row, err = row.Update().Where(qualityprofile.VersionEQ(row.Version)).SetName(input.Name).
			SetDescription(valueOf(input.Description)).SetItems(input.Items).SetCutoff(input.Cutoff).
			SetUpgradesAllowed(input.UpgradesAllowed).SetMinCfScore(input.MinFormatScore).
			SetUpgradeUntilScore(input.UpgradeUntilScore).SetUpgradeScoreIncrement(input.UpgradeScoreIncrement).
			SetLanguage(ProfileLanguage(input.Language)).AddVersion(1).Save(ctx)
		switch {
		case ent.IsConstraintError(err):
			return profileError("conflict", "A quality profile with this name already exists.")
		case ent.IsNotFound(err):
			return profileError("precondition_failed", "The quality profile changed. Reload it and try again.")
		case err != nil:
			return err
		}
		if _, err := tx.Catalog.ProfileScore.Delete().Where(profilescore.QualityProfileIDEQ(id)).Exec(ctx); err != nil {
			return err
		}
		if err := setProfileScores(ctx, tx.Catalog, id, input.FormatScores); err != nil {
			return err
		}
		if body, err = ReadQualityProfile(ctx, tx.Catalog, row); err != nil {
			return err
		}
		return ProfileChanged(ctx, tx, audit, "quality_profile", row.ID, row.Name, "updated")
	})
	return body, err
}

func (app *Service) DeleteQualityProfile(ctx context.Context, id int64, matchesVersion func(int) bool, project func(context.Context, *store.Tx, int64) error) error {
	return app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := MovieQualityProfile(ctx, tx.Catalog, id)
		if err != nil {
			return notFound(err, "Quality profile not found")
		}
		if !matchesVersion(int(row.Version)) {
			return profileError("precondition_failed", "If-Match does not match the current quality profile version.")
		}
		if err := CheckLocalRow(row.PcdEntityID, "quality profile"); err != nil {
			return err
		}
		linked, err := tx.Catalog.SlotProfile.Query().Where(slotprofile.QualityProfileIDEQ(id)).Exist(ctx)
		if err != nil {
			return err
		}
		if linked {
			return profileError("profile_in_use", "A movie slot uses this profile. Link the slot to another profile first.")
		}
		if err := tx.Catalog.QualityProfile.DeleteOneID(id).Exec(ctx); err != nil {
			return err
		}
		if err := project(ctx, tx, id); err != nil {
			return err
		}
		return ProfileChanged(ctx, tx, audit, "quality_profile", id, row.Name, "deleted")
	})
}

func (app *Service) CreateCustomFormat(ctx context.Context, input CustomFormatInput) (CustomFormatView, error) {
	var body CustomFormatView
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := checkFormatInput(input); err != nil {
			return err
		}
		row, err := tx.Catalog.CustomFormat.Create().SetName(input.Name).SetDescription(valueOf(input.Description)).
			SetIncludeInRename(input.IncludeInRename).Save(ctx)
		if ent.IsConstraintError(err) {
			return profileError("conflict", "A custom format with this name already exists.")
		}
		if err != nil {
			return err
		}
		if err := setFormatConditions(ctx, tx.Catalog, row.ID, input.Conditions); err != nil {
			return err
		}
		if body, err = ReadCustomFormat(ctx, tx.Catalog, row); err != nil {
			return err
		}
		return ProfileChanged(ctx, tx, audit, "custom_format", row.ID, row.Name, "created")
	})
	return body, err
}

func (app *Service) ReplaceCustomFormat(ctx context.Context, id int64, matchesVersion func(int) bool, input CustomFormatInput) (CustomFormatView, error) {
	var body CustomFormatView
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.CustomFormat.Get(ctx, id)
		if err != nil {
			return notFound(err, "Custom format not found")
		}
		if !matchesVersion(int(row.Version)) {
			return profileError("precondition_failed", "If-Match does not match the current custom format version.")
		}
		if err := CheckLocalRow(row.PcdEntityID, "custom format"); err != nil {
			return err
		}
		if err := checkFormatInput(input); err != nil {
			return err
		}
		row, err = row.Update().Where(customformat.VersionEQ(row.Version)).SetName(input.Name).
			SetDescription(valueOf(input.Description)).SetIncludeInRename(input.IncludeInRename).AddVersion(1).Save(ctx)
		switch {
		case ent.IsConstraintError(err):
			return profileError("conflict", "A custom format with this name already exists.")
		case ent.IsNotFound(err):
			return profileError("precondition_failed", "The custom format changed. Reload it and try again.")
		case err != nil:
			return err
		}
		if _, err := tx.Catalog.CustomFormatCondition.Delete().Where(customformatcondition.CustomFormatIDEQ(id)).Exec(ctx); err != nil {
			return err
		}
		if err := setFormatConditions(ctx, tx.Catalog, id, input.Conditions); err != nil {
			return err
		}
		if body, err = ReadCustomFormat(ctx, tx.Catalog, row); err != nil {
			return err
		}
		ids, err := tx.Catalog.ProfileScore.Query().Where(profilescore.CustomFormatIDEQ(id)).
			QueryQualityProfile().IDs(ctx)
		if err != nil {
			return err
		}
		if err := tx.Catalog.QualityProfile.Update().Where(qualityprofile.IDIn(ids...)).AddVersion(1).Exec(ctx); err != nil {
			return err
		}
		return ProfileChanged(ctx, tx, audit, "custom_format", row.ID, row.Name, "updated", ids...)
	})
	return body, err
}

func (app *Service) DeleteCustomFormat(ctx context.Context, id int64, matchesVersion func(int) bool) error {
	return app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.CustomFormat.Get(ctx, id)
		if err != nil {
			return notFound(err, "Custom format not found")
		}
		if !matchesVersion(int(row.Version)) {
			return profileError("precondition_failed", "If-Match does not match the current custom format version.")
		}
		if err := CheckLocalRow(row.PcdEntityID, "custom format"); err != nil {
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
		return ProfileChanged(ctx, tx, audit, "custom_format", id, row.Name, "deleted", profiles...)
	})
}

func MovieQualityProfile(ctx context.Context, catalog *ent.Client, id int64) (*ent.QualityProfile, error) {
	return catalog.QualityProfile.Query().Where(qualityprofile.IDEQ(id), qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).Only(ctx)
}

// ProfileChanged audits the write and publishes profiles.changed (PRF-087).
func ProfileChanged(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, kind string, id int64, name, action string, profiles ...int64) error {
	if err := audit.Record(identity.AuditRecord{Action: kind + "." + action, TargetType: kind, TargetID: fmt.Sprint(id),
		TargetName: name, Outcome: auditevent.OutcomeOk}); err != nil {
		return err
	}
	if kind == "quality_profile" {
		profiles = []int64{id}
	}
	return evaluation.PublishProfileChange(ctx, tx, map[string]any{
		"type": "profiles.changed", "kind": kind, "id": id, "action": action, "profileIds": profiles,
	})
}

func ProfileLanguage(language *string) string {
	value := strings.ToLower(strings.TrimSpace(valueOf(language)))
	if value == "any" {
		return ""
	}
	return value
}

// CheckLocalRow rejects a local write of a row the PCD materialiser owns
// (07-profiles §3.16); it is changed through its profile entity.
func CheckLocalRow(entityID *int64, what string) error {
	if entityID == nil {
		return nil
	}
	return profileError("profile_entity_unsupported",
		fmt.Sprintf("This %s comes from a linked profile database. Edit profile entity %d under Profile databases instead.", what, *entityID))
}

func CheckProfileInput(ctx context.Context, client *ent.Client, input QualityProfileInput) error {
	language := ProfileLanguage(input.Language)
	if language != "" && language != "original" && !validLanguageCode(language) {
		return invalidProfile("The language must be an ISO 639 code, original or any.")
	}
	err := evaluate.Validate(evaluate.Profile{
		Name: input.Name, Items: evaluation.EvaluateItems(input.Items), Cutoff: input.Cutoff,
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
		if seen[score.FormatID] {
			return invalidProfile(fmt.Sprintf("Custom format %d is scored twice.", score.FormatID))
		}
		seen[score.FormatID] = true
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

func setProfileScores(ctx context.Context, client *ent.Client, profile int64, scores []evaluation.DraftScore) error {
	builders := make([]*ent.ProfileScoreCreate, 0, len(scores))
	for _, score := range scores {
		if score.Score == 0 {
			continue
		}
		builders = append(builders, client.ProfileScore.Create().SetQualityProfileID(profile).
			SetCustomFormatID(score.FormatID).SetDomain(anyDomain).SetScore(score.Score))
	}
	if len(builders) == 0 {
		return nil
	}
	return client.ProfileScore.CreateBulk(builders...).Exec(ctx)
}

// checkFormatInput compiles the conditions with the shared engine
// (PRF-089); the error names the condition, never the pattern text.
func checkFormatInput(input CustomFormatInput) error {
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
		conditions = append(conditions, c)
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

func setFormatConditions(ctx context.Context, client *ent.Client, format int64, conditions []cond.Condition) error {
	builders := make([]*ent.CustomFormatConditionCreate, 0, len(conditions))
	for i, c := range conditions {
		builders = append(builders, client.CustomFormatCondition.Create().SetCustomFormatID(format).SetPosition(i).
			SetName(c.Name).SetType(string(c.Type)).SetDomain(anyDomain).SetNegate(c.Negate).SetRequired(c.Required).
			SetPayload(model.ConditionPayload{Patterns: c.Patterns, Values: c.Values, Except: c.Except, Min: c.Min, Max: c.Max}))
	}
	return client.CustomFormatCondition.CreateBulk(builders...).Exec(ctx)
}

const anyDomain = "*"

type QualityProfileInput struct {
	Name                                                     string
	Description, Language                                    *string
	Items                                                    []model.QualityProfileItem
	Cutoff                                                   string
	UpgradesAllowed                                          bool
	MinFormatScore, UpgradeUntilScore, UpgradeScoreIncrement int
	FormatScores                                             []evaluation.DraftScore
}

type CustomFormatInput struct {
	Name            string
	Description     *string
	IncludeInRename bool
	Conditions      []cond.Condition
}

func valueOf[T any](p *T) T {
	if p != nil {
		return *p
	}
	var zero T
	return zero
}

func invalidProfile(detail string) error { return profileError("invalid_profile", detail) }
func invalidFormat(detail string) error  { return profileError("invalid_custom_format", detail) }

func notFound(err error, detail string) error {
	if ent.IsNotFound(err) {
		return profileError("not_found", detail)
	}
	return err
}

type QualityProfileView struct {
	Row    *ent.QualityProfile
	Scores []*ent.ProfileScore
	Slots  []string
}

func ReadQualityProfile(ctx context.Context, client *ent.Client, row *ent.QualityProfile) (QualityProfileView, error) {
	scores, err := client.ProfileScore.Query().Where(profilescore.QualityProfileIDEQ(row.ID)).
		Order(ent.Asc(profilescore.FieldCustomFormatID)).All(ctx)
	if err != nil {
		return QualityProfileView{}, err
	}
	slots, err := client.SlotProfile.Query().Where(slotprofile.QualityProfileIDEQ(row.ID)).
		Order(ent.Asc(slotprofile.FieldSlot)).Select(slotprofile.FieldSlot).Strings(ctx)
	if err != nil {
		return QualityProfileView{}, err
	}
	return QualityProfileView{Row: row, Scores: scores, Slots: slots}, nil
}

type CustomFormatView struct {
	Row        *ent.CustomFormat
	Conditions []*ent.CustomFormatCondition
}

func ReadCustomFormat(ctx context.Context, client *ent.Client, row *ent.CustomFormat) (CustomFormatView, error) {
	conditions, err := evaluation.FormatConditions(ctx, client, row.ID)
	if err != nil {
		return CustomFormatView{}, err
	}
	return CustomFormatView{Row: row, Conditions: conditions}, nil
}
