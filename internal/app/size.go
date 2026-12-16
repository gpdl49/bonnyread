package app

import (
	"context"
	"math"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/auditevent"
	"github.com/oapi-codegen/nullable"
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
	validRate := func(n float64) bool { return !math.IsNaN(n) && n >= 0 && n <= 1e6 }
	if !input.MaxMbPerMinute.IsNull() {
		maximum, err := input.MaxMbPerMinute.Get()
		if err != nil || !validRate(maximum) || maximum <= 0 || maximum < max(def.Min, def.Preferred) {
			return gen.QualitySize{}, problem(http.StatusUnprocessableEntity, "invalid_quality_size", "Maximum must be positive and at least the minimum and preferred sizes.")
		}
		def.Max = &maximum
	}
	if !validRate(def.Min) || !validRate(def.Preferred) || def.Preferred != 0 && def.Preferred < def.Min {
		return gen.QualitySize{}, problem(http.StatusUnprocessableEntity, "invalid_quality_size", "Enter valid non-negative rates. A nonzero preferred size must be at least the minimum.")
	}
	err := app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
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
		if err := audit.record(auditRecord{action: "quality_size.updated", targetType: "quality_size", targetID: id, outcome: auditevent.OutcomeOk}); err != nil {
			return err
		}
		return tx.Publish(ctx, "profiles", "profiles.changed", map[string]any{"type": "profiles.changed", "kind": "quality_size", "qualityId": id})
	})
	return qualitySizeBody(id, def), err
}
