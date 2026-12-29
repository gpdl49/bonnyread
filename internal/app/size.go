package app

import (
	"context"
	"math"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

func movieSizeDefinitions(ctx context.Context, catalog *ent.Client) (map[string]evaluate.SizeDefinition, error) {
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

func qualitySizeBody(id string, def evaluate.SizeDefinition) gen.QualitySize {
	maximum := nullable.NewNullNullable[float64]()
	if def.Max != nil {
		maximum = nullable.NewNullableWithValue(*def.Max)
	}
	return gen.QualitySize{QualityId: id, MinMbPerMinute: def.Min, PreferredMbPerMinute: def.Preferred, MaxMbPerMinute: maximum}
}

func (app *App) ListQualitySizes(ctx context.Context) (gen.QualitySizes, error) {
	definitions, err := movieSizeDefinitions(ctx, app.store.Catalog)
	if err != nil {
		return gen.QualitySizes{}, err
	}
	qualities := quality.Movie()
	body := gen.QualitySizes{Items: make([]gen.QualitySize, 0, len(qualities))}
	for _, q := range qualities {
		body.Items = append(body.Items, qualitySizeBody(q.ID, definitions[q.ID]))
	}
	return body, nil
}

func (app *App) ReplaceQualitySize(ctx context.Context, id string, input gen.QualitySizeInput) (gen.QualitySize, error) {
	if _, ok := quality.Lookup(id); !ok {
		return gen.QualitySize{}, problem(http.StatusNotFound, "not_found", "Movie quality not found")
	}
	def := evaluate.SizeDefinition{Min: input.MinMbPerMinute, Preferred: input.PreferredMbPerMinute}
	if !input.MaxMbPerMinute.IsNull() {
		maximum, err := input.MaxMbPerMinute.Get()
		if err != nil {
			return gen.QualitySize{}, problem(http.StatusUnprocessableEntity, "invalid_quality_size", invalidQualityMaximum)
		}
		def.Max = &maximum
	}
	if reason := invalidQualitySize(def); reason != "" {
		return gen.QualitySize{}, problem(http.StatusUnprocessableEntity, "invalid_quality_size", reason)
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := saveQualitySize(ctx, tx, id, def); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "quality_size.updated", TargetType: "quality_size", TargetID: id, Outcome: auditevent.OutcomeOk})
	})
	return qualitySizeBody(id, def), err
}

const invalidQualityMaximum = "Maximum must be positive and at least the minimum and preferred sizes."

// invalidQualitySize says why a size definition is refused, or "".
func invalidQualitySize(def evaluate.SizeDefinition) string {
	validRate := func(n float64) bool { return !math.IsNaN(n) && n >= 0 && n <= 1e6 }
	if def.Max != nil && (!validRate(*def.Max) || *def.Max <= 0 || *def.Max < max(def.Min, def.Preferred)) {
		return invalidQualityMaximum
	}
	if !validRate(def.Min) || !validRate(def.Preferred) || def.Preferred != 0 && def.Preferred < def.Min {
		return "Enter valid non-negative rates. A nonzero preferred size must be at least the minimum."
	}
	return ""
}

// saveQualitySize writes a quality's size definition and publishes the change.
func saveQualitySize(ctx context.Context, tx *store.Tx, id string, def evaluate.SizeDefinition) error {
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
	return tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{"type": "profiles.changed", "kind": "quality_size", "qualityId": id})
}
