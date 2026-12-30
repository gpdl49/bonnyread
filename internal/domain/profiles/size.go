package profiles

import (
	"context"
	"math"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func MovieSizeDefinitions(ctx context.Context, catalog *ent.Client) (map[string]evaluate.SizeDefinition, error) {
	qualities := quality.Movie()
	definitions := make(map[string]evaluate.SizeDefinition, len(qualities))
	for _, q := range qualities {
		definitions[q.ID] = evaluate.DefaultSizeDefinition(q)
	}
	saved, err := catalog.QualitySize.Query().All(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range saved {
		definitions[row.ID] = evaluate.SizeDefinition{Min: row.MinMBPerMinute, Preferred: row.PreferredMBPerMinute, Max: row.MaxMBPerMinute}
	}
	return definitions, nil
}

const InvalidQualityMaximum = "Maximum must be positive and at least the minimum and preferred sizes."

// InvalidQualitySize says why a size definition is refused, or "".
func InvalidQualitySize(def evaluate.SizeDefinition) string {
	validRate := func(n float64) bool { return !math.IsNaN(n) && n >= 0 && n <= 1e6 }
	if def.Max != nil && (!validRate(*def.Max) || *def.Max <= 0 || *def.Max < max(def.Min, def.Preferred)) {
		return InvalidQualityMaximum
	}
	if !validRate(def.Min) || !validRate(def.Preferred) || def.Preferred != 0 && def.Preferred < def.Min {
		return "Enter valid non-negative rates. A nonzero preferred size must be at least the minimum."
	}
	return ""
}

// SaveQualitySize writes a quality's size definition and publishes the change.
func SaveQualitySize(ctx context.Context, tx *store.Tx, id string, def evaluate.SizeDefinition) error {
	update := tx.Catalog.QualitySize.UpdateOneID(id).SetMinMBPerMinute(def.Min).SetPreferredMBPerMinute(def.Preferred)
	if def.Max == nil {
		update.ClearMaxMBPerMinute()
	} else {
		update.SetMaxMBPerMinute(*def.Max)
	}
	if _, err := update.Save(ctx); ent.IsNotFound(err) {
		if err := tx.Catalog.QualitySize.Create().SetID(id).SetMinMBPerMinute(def.Min).SetPreferredMBPerMinute(def.Preferred).SetNillableMaxMBPerMinute(def.Max).Exec(ctx); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return evaluation.PublishProfileChange(ctx, tx, map[string]any{"type": "profiles.changed", "kind": "quality_size", "qualityId": id})
}

func (app *Service) ReplaceQualitySize(ctx context.Context, id string, def evaluate.SizeDefinition) error {
	return app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := SaveQualitySize(ctx, tx, id, def); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "quality_size.updated", TargetType: "quality_size", TargetID: id, Outcome: auditevent.OutcomeOk})
	})
}
