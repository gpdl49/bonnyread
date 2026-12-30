package profiles

import (
	"context"
	"fmt"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
)

type PresetSource struct {
	Database, Name string
	Entity         int64
	Commit         string
}

func LoadPresetSource(ctx context.Context, catalog *ent.Client, name string, entityID int64) (PresetSource, error) {
	source := PresetSource{Name: name, Entity: entityID}
	entity, err := catalog.PcdEntity.Get(ctx, entityID)
	if err != nil {
		return source, err
	}
	database, err := catalog.PcdDatabase.Get(ctx, entity.DatabaseID)
	if err != nil {
		return source, err
	}
	source.Database = database.ShortName
	source.Commit = valueOf(database.PinnedCommit)
	return source, nil
}

func (s PresetSource) Diff() map[string]any {
	diff := map[string]any{"database": s.Database, "preset": s.Name, "entityId": s.Entity}
	if s.Commit != "" {
		diff["commit"] = s.Commit
	}
	return diff
}

// ApplyMediaSettingsPreset copies the propers and repacks policy of a preset
// into the media settings of its kind.
func (app *Service) ApplyMediaSettingsPreset(ctx context.Context, id int64) (MediaPresetResult, error) {
	var body MediaPresetResult
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		preset, err := tx.Catalog.MediaSettingsPreset.Get(ctx, id)
		if err != nil {
			return notFound(err, "Preset not found.")
		}
		source, err := LoadPresetSource(ctx, tx.Catalog, preset.Name, preset.PcdEntityID)
		if err != nil {
			return err
		}
		kind := mediasettings.MediaKind(preset.Kind)
		current, err := tx.Catalog.MediaSettings.Query().Where(mediasettings.MediaKindEQ(kind)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		before := current
		skipped := []PresetSkip{PresetSkip{Field: "enableMediaInfo", Reason: "This server has no media info setting."}}
		settings, after := before, map[string]any{}
		propers, known := StoredPropers(evaluate.Propers(preset.PropersRepacks))
		if !known {
			skipped = append(skipped, PresetSkip{Field: "propersRepacks", Reason: "The preset has no known value."})
		} else {
			row, err := app.SaveMediaSettings(ctx, tx, kind, propers)
			if err != nil {
				return err
			}
			settings = row
			after["propersRepacks"] = mediaPolicyName(settings)
		}
		body = MediaPresetResult{Kind: kind, Settings: settings, Skipped: skipped}
		return audit.Record(identity.AuditRecord{Action: "media_settings.preset_applied", TargetType: "media_settings", TargetID: string(kind),
			TargetName: string(kind), Outcome: auditevent.OutcomeOk, Diff: map[string]any{
				"source": source.Diff(),
				"before": map[string]any{"propersRepacks": mediaPolicyName(before)}, "after": after,
			}})
	})
	return body, err
}

// ApplyQualitySizePreset copies a preset's sizes into the quality sizes. Both
// media kinds evaluate video with this one set. Preset and setting are both in
// MB per minute; a preset maximum of 0 is unlimited.
func (app *Service) ApplyQualitySizePreset(ctx context.Context, id int64) (SizePresetResult, error) {
	var body SizePresetResult
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		preset, err := tx.Catalog.QualitySizePreset.Get(ctx, id)
		if err != nil {
			return notFound(err, "Preset not found.")
		}
		source, err := LoadPresetSource(ctx, tx.Catalog, preset.Name, preset.PcdEntityID)
		if err != nil {
			return err
		}
		body = SizePresetResult{Items: []QualitySize{}, Skipped: []PresetSkip{}}
		for _, row := range preset.Rows {
			if _, ok := quality.Lookup(row.Quality); !ok {
				body.Skipped = append(body.Skipped, PresetSkip{Field: row.Quality, Reason: "This server has no such video quality."})
				continue
			}
			def := evaluate.SizeDefinition{Min: row.Min, Preferred: row.Preferred}
			if row.Max != 0 {
				def.Max = &row.Max
			}
			if reason := InvalidQualitySize(def); reason != "" {
				body.Skipped = append(body.Skipped, PresetSkip{Field: row.Quality, Reason: reason})
				continue
			}
			if err := SaveQualitySize(ctx, tx, row.Quality, def); err != nil {
				return err
			}
			body.Items = append(body.Items, QualitySize{QualityID: row.Quality, Min: def.Min, Preferred: def.Preferred, Max: def.Max})
		}
		return audit.Record(identity.AuditRecord{Action: "quality_size.preset_applied", TargetType: "quality_size_preset",
			TargetID: fmt.Sprint(preset.ID), TargetName: preset.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"source": source.Diff(), "after": body.Items}})
	})
	return body, err
}

type PresetSkip struct {
	Field  string
	Reason string
}

type MediaPresetResult struct {
	Kind     mediasettings.MediaKind
	Settings *ent.MediaSettings
	Skipped  []PresetSkip
}

type SizePresetResult struct {
	Items   []QualitySize
	Skipped []PresetSkip
}

// QualitySize is also serialized in the audit diff for a preset application.
type QualitySize struct {
	Max       *float64 `json:"maxMbPerMinute"`
	Min       float64  `json:"minMbPerMinute"`
	Preferred float64  `json:"preferredMbPerMinute"`
	QualityID string   `json:"qualityId"`
}

func mediaPolicyName(row *ent.MediaSettings) string {
	if row != nil {
		switch row.PropersRepacks {
		case mediasettings.PropersRepacksDoNotUpgrade:
			return "doNotUpgrade"
		case mediasettings.PropersRepacksDoNotPrefer:
			return "doNotPrefer"
		}
	}
	return "preferAndUpgrade"
}

// ApplyNamingPreset supplies the original audit transaction to the naming
// applicator. The caller lends the root lock used by its other edits.
func (app *Service) ApplyNamingPreset(ctx context.Context, id int64, lockRoot func() func(),
	apply func(*store.Tx, *identity.AuditSink, *ent.NamingPreset) error,
) error {
	found, err := app.store.Catalog.NamingPreset.Get(ctx, id)
	if err != nil {
		return notFound(err, "Preset not found.")
	}
	if namingscheme.Kind(found.Kind) == namingscheme.KindTv {
		unlock := lockRoot()
		defer unlock()
	}
	return app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		preset, err := tx.Catalog.NamingPreset.Get(ctx, id)
		if err != nil {
			return notFound(err, "Preset not found.")
		}
		return apply(tx, audit, preset)
	})
}
