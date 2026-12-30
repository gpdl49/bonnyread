package app

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Applying a preset copies its values into this server's settings once
// (07-profiles PRF-110). Nothing links the settings back to the preset, so a
// later pull changes only the preset. The audit event records the source.

func skippedField(field, reason string) gen.PresetSkippedField {
	return gen.PresetSkippedField{Field: field, Reason: reason}
}

const unknownPresetValue = "The preset has no known value, so the built-in default is used."

// namingFromPreset maps a naming preset onto a naming scheme. Preset formats
// use the Radarr and Sonarr token syntax, which naming templates share.
func namingFromPreset(p *ent.NamingPreset) (namingscheme.Kind, model.NamingTemplates, model.NamingOptions, []gen.PresetSkippedField) {
	kind := namingscheme.Kind(p.Kind)
	skipped := []gen.PresetSkippedField{}
	pick := func(field, value, builtin string) string {
		if value != "" {
			return value
		}
		skipped = append(skipped, skippedField(field, unknownPresetValue))
		return builtin
	}
	builtin := namingsvc.BuiltinScheme(kind)
	options := model.NamingOptions{
		Rename: p.Rename, ColonMode: string(builtin.Options.ColonMode), IllegalMode: string(naming.IllegalDelete),
	}
	if p.ReplaceIllegalCharacters {
		options.IllegalMode = string(naming.IllegalReplace)
	}
	options.ColonMode = pick("colonReplacement", p.ColonReplacementFormat, options.ColonMode)
	if options.ColonMode == string(naming.ColonCustom) {
		options.ColonCustom = p.CustomColonReplacementFormat
	}
	var templates model.NamingTemplates
	if kind == namingscheme.KindTv {
		templates.ContainerFolder = pick("titleFolderFormat", p.SeriesFolderFormat, builtin.Templates.ContainerFolder)
		templates.File = pick("standardFormat", p.StandardEpisodeFormat, builtin.Templates.File)
		templates.FileDaily = pick("dailyFormat", p.DailyEpisodeFormat, valueOf(builtin.Templates.FileDaily))
		templates.FileAnime = pick("animeFormat", p.AnimeEpisodeFormat, valueOf(builtin.Templates.FileAnime))
		templates.SeasonFolder = pick("seasonFolderFormat", p.SeasonFolderFormat, valueOf(builtin.Templates.SeasonFolder))
		templates.SpecialsFolder = valueOf(builtin.Templates.SpecialsFolder)
		options.RangeStyle = pick("multiStyle", p.MultiEpisodeStyle, "")
	} else {
		templates.ContainerFolder = pick("movieFolderFormat", p.MovieFolderFormat, builtin.Templates.ContainerFolder)
		templates.File = pick("movieFormat", p.MovieFormat, builtin.Templates.File)
	}
	return kind, templates, options, skipped
}

// checkPresetNaming refuses a preset whose formats this server cannot render,
// naming the tokens it does not have, so no broken template is written.
func checkPresetNaming(kind namingscheme.Kind, templates model.NamingTemplates, options model.NamingOptions) error {
	input := namingsvc.NamingSchemeInput{Templates: namingsvc.NamingTemplatesResource(templates), Options: namingsvc.NamingOptions{
		Rename: options.Rename, ColonMode: namingsvc.NamingOptionsColonMode(options.ColonMode),
		IllegalMode: namingsvc.NamingOptionsIllegalMode(options.IllegalMode),
	}}
	if options.ColonCustom != "" {
		input.Options.ColonCustom = &options.ColonCustom
	}
	if options.RangeStyle != "" {
		style := namingsvc.NamingOptionsRangeStyle(options.RangeStyle)
		input.Options.RangeStyle = &style
	}
	err := namingsvc.ValidateSchemeWrite(kind, input)
	if err == nil {
		return nil
	}
	validate := naming.Validate
	if kind == namingscheme.KindTv {
		validate = naming.ValidateTV
	}
	var unknown []string
	for _, template := range []string{templates.ContainerFolder, templates.File, templates.FileDaily,
		templates.FileAnime, templates.SeasonFolder, templates.SpecialsFolder} {
		if template == "" {
			continue
		}
		// The slot does not change which tokens exist.
		for _, issue := range validate(template, naming.SlotContainerFolder) {
			if issue.Code == naming.CodeUnknownToken && !slices.Contains(unknown, issue.Token) {
				unknown = append(unknown, issue.Token)
			}
		}
	}
	refused, ok := err.(*namingsvc.Problem)
	if !ok {
		return err
	}
	refused.Detail = "The preset's naming formats are not valid here, so nothing was changed."
	if len(unknown) > 0 {
		refused.Detail = "The preset uses naming tokens this server does not have: " + strings.Join(unknown, ", ") + ". Nothing was changed."
	}
	return refused
}

// schemeForPreset returns the stored scheme of the preset's name when it has
// the same content, and otherwise creates one under the first free name. A
// scheme is never overwritten.
func schemeForPreset(ctx context.Context, tx *store.Tx, kind namingscheme.Kind, templates model.NamingTemplates,
	options model.NamingOptions, source profiles.PresetSource, preset string) (*ent.NamingScheme, bool, error) {
	const maxName = 64
	for n := 1; ; n++ {
		suffix := ""
		if n > 1 {
			suffix = fmt.Sprintf(" (%d)", n)
		}
		base := []rune(preset)
		if room := maxName - len(suffix); len(base) > room {
			base = base[:room]
		}
		name := string(base) + suffix
		row, err := tx.Catalog.NamingScheme.Query().Where(namingscheme.KindEQ(kind), namingscheme.NameEQ(name)).Only(ctx)
		switch {
		case err == nil && row.Templates == templates && row.Options == options:
			return row, false, nil
		case err == nil:
			continue
		case !ent.IsNotFound(err):
			return nil, false, err
		}
		now := time.Now().UTC()
		row, err = tx.Catalog.NamingScheme.Create().SetID("ns_" + uuid.NewString()).SetKind(kind).SetName(name).
			SetTemplates(templates).SetOptions(options).SetCreatedAt(now).SetUpdatedAt(now).
			SetSourcePreset(&model.NamingPresetSource{
				Source: string(gen.ProfileDatabasePreset), CapturedAt: now.Format(time.RFC3339Nano),
				Database: source.Database, PresetName: source.Name, EntityID: source.Entity, Commit: source.Commit,
			}).Save(ctx)
		if err != nil {
			return nil, false, namingsvc.NamingWriteError(err)
		}
		return row, true, nil
	}
}

// ApplyNamingPreset copies a naming preset into a stored scheme and selects
// it for the library root of its kind.
func (app *App) ApplyNamingPreset(ctx context.Context, id int64) (gen.NamingPresetApplyResult, error) {
	var body gen.NamingPresetApplyResult
	err := app.profileService().ApplyNamingPreset(ctx, id, func() func() {
		// R7 moves the shared root lock with the library service.
		app.rootMu.Lock()
		return app.rootMu.Unlock
	}, func(tx *store.Tx, audit *identity.AuditSink, preset *ent.NamingPreset) error {
		kind, templates, options, skipped := namingFromPreset(preset)
		if err := checkPresetNaming(kind, templates, options); err != nil {
			return err
		}
		source, err := profiles.LoadPresetSource(ctx, tx.Catalog, preset.Name, preset.PcdEntityID)
		if err != nil {
			return err
		}
		row, created, err := schemeForPreset(ctx, tx, kind, templates, options, source, preset.Name)
		if err != nil {
			return err
		}
		scheme := namingsvc.NamingSchemeResource(row)
		if created {
			if err := namingsvc.PublishNaming(ctx, tx, namingsvc.SchemeCreated, scheme); err != nil {
				return err
			}
		}
		assigned := true
		root, err := namingsvc.AssignmentRoot(ctx, tx.Catalog, kind)
		if refused, ok := err.(*namingsvc.Problem); ok && refused.Status == http.StatusNotFound {
			assigned = false
			skipped = append(skipped, skippedField("assignment", refused.Detail))
		} else if err != nil {
			return err
		}
		var previous *string
		if assigned {
			previous = root.DefaultNamingSchemeID
			if valueOf(previous) != row.ID {
				updated, err := root.Update().AddVersion(1).SetDefaultNamingSchemeID(row.ID).Save(ctx)
				if err != nil {
					return err
				}
				// Root folder events describe movie roots.
				if kind == namingscheme.KindMovie {
					if err := libraryroots.PublishRootFolder(ctx, tx, updated, "updated"); err != nil {
						return err
					}
				}
				if err := namingsvc.PublishNaming(ctx, tx, namingsvc.AssignmentUpdated, scheme); err != nil {
					return err
				}
			}
		}
		body = gen.NamingPresetApplyResult{Scheme: httpapi.NamingSchemeToWire(scheme), Assigned: assigned, Skipped: skipped}
		return audit.Record(identity.AuditRecord{Action: "naming.preset_applied", TargetType: "naming_scheme", TargetID: row.ID,
			TargetName: row.Name, Outcome: auditevent.OutcomeOk, Diff: map[string]any{
				"source": source.Diff(),
				"before": map[string]any{"schemeId": previous},
				"after":  map[string]any{"templates": templates, "options": options, "assigned": assigned},
			}})
	})
	return body, httpapi.NamingProblem(httpapi.ProfileProblem(err))
}

func (app *App) ApplyMediaSettingsPreset(ctx context.Context, id int64) (gen.MediaSettingsPresetApplyResult, error) {
	result, err := app.profileService().ApplyMediaSettingsPreset(ctx, id)
	if result.Skipped == nil {
		return gen.MediaSettingsPresetApplyResult{}, httpapi.ProfileProblem(err)
	}
	return gen.MediaSettingsPresetApplyResult{Settings: httpapi.MediaSettingsBody(result.Kind, result.Settings),
		Skipped: presetSkips(result.Skipped)}, httpapi.ProfileProblem(err)
}

func (app *App) ApplyQualitySizePreset(ctx context.Context, id int64) (gen.QualitySizePresetApplyResult, error) {
	result, err := app.profileService().ApplyQualitySizePreset(ctx, id)
	if result.Items == nil {
		return gen.QualitySizePresetApplyResult{}, httpapi.ProfileProblem(err)
	}
	body := gen.QualitySizePresetApplyResult{Items: make([]gen.QualitySize, 0, len(result.Items)), Skipped: presetSkips(result.Skipped)}
	for _, item := range result.Items {
		body.Items = append(body.Items, httpapi.QualitySizeBody(item.QualityID, evaluate.SizeDefinition{Min: item.Min, Preferred: item.Preferred, Max: item.Max}))
	}
	return body, httpapi.NamingProblem(httpapi.ProfileProblem(err))
}

func presetSkips(skipped []profiles.PresetSkip) []gen.PresetSkippedField {
	body := make([]gen.PresetSkippedField, 0, len(skipped))
	for _, field := range skipped {
		body = append(body, skippedField(field.Field, field.Reason))
	}
	return body
}
