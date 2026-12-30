package app

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Applying a preset copies its values into this server's settings once
// (07-profiles PRF-110). Nothing links the settings back to the preset, so a
// later pull changes only the preset. The audit event records the source.

type presetSource struct {
	database, name string
	entity         int64
	commit         string
}

func loadPresetSource(ctx context.Context, catalog *ent.Client, name string, entityID int64) (presetSource, error) {
	source := presetSource{name: name, entity: entityID}
	entity, err := catalog.PcdEntity.Get(ctx, entityID)
	if err != nil {
		return source, err
	}
	database, err := catalog.PcdDatabase.Get(ctx, entity.DatabaseID)
	if err != nil {
		return source, err
	}
	source.database = database.ShortName
	source.commit = valueOf(database.PinnedCommit)
	return source, nil
}

func (s presetSource) diff() map[string]any {
	diff := map[string]any{"database": s.database, "preset": s.name, "entityId": s.entity}
	if s.commit != "" {
		diff["commit"] = s.commit
	}
	return diff
}

func presetNotFound(err error) error {
	if ent.IsNotFound(err) {
		return problem(http.StatusNotFound, "not_found", "Preset not found.")
	}
	return err
}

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
	builtin := builtinScheme(kind)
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
	input := gen.NamingSchemeInput{Templates: namingTemplatesResource(templates), Options: gen.NamingOptions{
		Rename: options.Rename, ColonMode: gen.NamingOptionsColonMode(options.ColonMode),
		IllegalMode: gen.NamingOptionsIllegalMode(options.IllegalMode),
	}}
	if options.ColonCustom != "" {
		input.Options.ColonCustom = &options.ColonCustom
	}
	if options.RangeStyle != "" {
		style := gen.NamingOptionsRangeStyle(options.RangeStyle)
		input.Options.RangeStyle = &style
	}
	err := validateSchemeWrite(kind, input)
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
	refused, ok := err.(*httpapi.Problem)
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
	options model.NamingOptions, source presetSource, preset string) (*ent.NamingScheme, bool, error) {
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
				Database: source.database, PresetName: source.name, EntityID: source.entity, Commit: source.commit,
			}).Save(ctx)
		if err != nil {
			return nil, false, namingWriteError(err)
		}
		return row, true, nil
	}
}

// ApplyNamingPreset copies a naming preset into a stored scheme and selects
// it for the library root of its kind.
func (app *App) ApplyNamingPreset(ctx context.Context, id int64) (gen.NamingPresetApplyResult, error) {
	var body gen.NamingPresetApplyResult
	found, err := app.store.Catalog.NamingPreset.Get(ctx, id)
	if err != nil {
		return body, presetNotFound(err)
	}
	if namingscheme.Kind(found.Kind) == namingscheme.KindTv {
		// The TV root is reserved; its row is guarded by rootMu like root edits.
		app.rootMu.Lock()
		defer app.rootMu.Unlock()
	}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		preset, err := tx.Catalog.NamingPreset.Get(ctx, id)
		if err != nil {
			return presetNotFound(err)
		}
		kind, templates, options, skipped := namingFromPreset(preset)
		if err := checkPresetNaming(kind, templates, options); err != nil {
			return err
		}
		source, err := loadPresetSource(ctx, tx.Catalog, preset.Name, preset.PcdEntityID)
		if err != nil {
			return err
		}
		row, created, err := schemeForPreset(ctx, tx, kind, templates, options, source, preset.Name)
		if err != nil {
			return err
		}
		scheme := namingSchemeResource(row)
		if created {
			if err := publishNaming(ctx, tx, gen.SchemeCreated, scheme); err != nil {
				return err
			}
		}
		assigned := true
		root, err := assignmentRoot(ctx, tx.Catalog, kind)
		if refused, ok := err.(*httpapi.Problem); ok && refused.Status == http.StatusNotFound {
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
					if err := publishRootFolder(ctx, tx, updated, "updated"); err != nil {
						return err
					}
				}
				if err := publishNaming(ctx, tx, gen.AssignmentUpdated, scheme); err != nil {
					return err
				}
			}
		}
		body = gen.NamingPresetApplyResult{Scheme: scheme, Assigned: assigned, Skipped: skipped}
		return audit.Record(identity.AuditRecord{Action: "naming.preset_applied", TargetType: "naming_scheme", TargetID: row.ID,
			TargetName: row.Name, Outcome: auditevent.OutcomeOk, Diff: map[string]any{
				"source": source.diff(),
				"before": map[string]any{"schemeId": previous},
				"after":  map[string]any{"templates": templates, "options": options, "assigned": assigned},
			}})
	})
	return body, err
}

// storedPropers is the stored setting of an EVL-068 policy.
func storedPropers(policy evaluate.Propers) (mediasettings.PropersRepacks, bool) {
	for stored, p := range propersByStored {
		if p == policy {
			return stored, true
		}
	}
	return "", false
}

// ApplyMediaSettingsPreset copies the propers and repacks policy of a preset
// into the media settings of its kind.
func (app *App) ApplyMediaSettingsPreset(ctx context.Context, id int64) (gen.MediaSettingsPresetApplyResult, error) {
	var body gen.MediaSettingsPresetApplyResult
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		preset, err := tx.Catalog.MediaSettingsPreset.Get(ctx, id)
		if err != nil {
			return presetNotFound(err)
		}
		source, err := loadPresetSource(ctx, tx.Catalog, preset.Name, preset.PcdEntityID)
		if err != nil {
			return err
		}
		kind := mediasettings.MediaKind(preset.Kind)
		current, err := tx.Catalog.MediaSettings.Query().Where(mediasettings.MediaKindEQ(kind)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		before := mediaSettingsBody(kind, current)
		skipped := []gen.PresetSkippedField{skippedField("enableMediaInfo", "This server has no media info setting.")}
		settings, after := before, map[string]any{}
		propers, known := storedPropers(evaluate.Propers(preset.PropersRepacks))
		if !known {
			skipped = append(skipped, skippedField("propersRepacks", "The preset has no known value."))
		} else {
			row, err := app.saveMediaSettings(ctx, tx, kind, propers)
			if err != nil {
				return err
			}
			settings = mediaSettingsBody(kind, row)
			after["propersRepacks"] = string(settings.PropersRepacks)
		}
		body = gen.MediaSettingsPresetApplyResult{Settings: settings, Skipped: skipped}
		return audit.Record(identity.AuditRecord{Action: "media_settings.preset_applied", TargetType: "media_settings", TargetID: string(kind),
			TargetName: string(kind), Outcome: auditevent.OutcomeOk, Diff: map[string]any{
				"source": source.diff(),
				"before": map[string]any{"propersRepacks": string(before.PropersRepacks)}, "after": after,
			}})
	})
	return body, err
}

// ApplyQualitySizePreset copies a preset's sizes into the quality sizes. Both
// media kinds evaluate video with this one set. Preset and setting are both in
// MB per minute; a preset maximum of 0 is unlimited.
func (app *App) ApplyQualitySizePreset(ctx context.Context, id int64) (gen.QualitySizePresetApplyResult, error) {
	var body gen.QualitySizePresetApplyResult
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		preset, err := tx.Catalog.QualitySizePreset.Get(ctx, id)
		if err != nil {
			return presetNotFound(err)
		}
		source, err := loadPresetSource(ctx, tx.Catalog, preset.Name, preset.PcdEntityID)
		if err != nil {
			return err
		}
		body = gen.QualitySizePresetApplyResult{Items: []gen.QualitySize{}, Skipped: []gen.PresetSkippedField{}}
		for _, row := range preset.Rows {
			if _, ok := quality.Lookup(row.Quality); !ok {
				body.Skipped = append(body.Skipped, skippedField(row.Quality, "This server has no such video quality."))
				continue
			}
			def := evaluate.SizeDefinition{Min: row.Min, Preferred: row.Preferred}
			if row.Max != 0 {
				def.Max = &row.Max
			}
			if reason := invalidQualitySize(def); reason != "" {
				body.Skipped = append(body.Skipped, skippedField(row.Quality, reason))
				continue
			}
			if err := saveQualitySize(ctx, tx, row.Quality, def); err != nil {
				return err
			}
			body.Items = append(body.Items, qualitySizeBody(row.Quality, def))
		}
		return audit.Record(identity.AuditRecord{Action: "quality_size.preset_applied", TargetType: "quality_size_preset",
			TargetID: fmt.Sprint(preset.ID), TargetName: preset.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"source": source.diff(), "after": body.Items}})
	})
	return body, err
}
