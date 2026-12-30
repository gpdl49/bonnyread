package app

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

func qualitySizeBody(id string, def evaluate.SizeDefinition) gen.QualitySize {
	maximum := nullable.NewNullNullable[float64]()
	if def.Max != nil {
		maximum = nullable.NewNullableWithValue(*def.Max)
	}
	return gen.QualitySize{QualityId: id, MinMbPerMinute: def.Min, PreferredMbPerMinute: def.Preferred, MaxMbPerMinute: maximum}
}

func (app *App) ListQualitySizes(ctx context.Context) (gen.QualitySizes, error) {
	definitions, err := profiles.MovieSizeDefinitions(ctx, app.store.Catalog)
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
			return gen.QualitySize{}, problem(http.StatusUnprocessableEntity, "invalid_quality_size", profiles.InvalidQualityMaximum)
		}
		def.Max = &maximum
	}
	if reason := profiles.InvalidQualitySize(def); reason != "" {
		return gen.QualitySize{}, problem(http.StatusUnprocessableEntity, "invalid_quality_size", reason)
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		if err := profiles.SaveQualitySize(ctx, tx, id, def); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "quality_size.updated", TargetType: "quality_size", TargetID: id, Outcome: auditevent.OutcomeOk})
	})
	return qualitySizeBody(id, def), err
}
