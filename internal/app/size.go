package app

import (
	"context"
	"net/http"

	httpapi "github.com/gpdl49/bonnyread/internal/api"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
)

func (app *App) ListQualitySizes(ctx context.Context) (gen.QualitySizes, error) {
	definitions, err := profiles.MovieSizeDefinitions(ctx, app.store.Catalog)
	if err != nil {
		return gen.QualitySizes{}, err
	}
	qualities := quality.Movie()
	body := gen.QualitySizes{Items: make([]gen.QualitySize, 0, len(qualities))}
	for _, q := range qualities {
		body.Items = append(body.Items, httpapi.QualitySizeBody(q.ID, definitions[q.ID]))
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
	err := app.profileService().ReplaceQualitySize(ctx, id, def)
	return httpapi.QualitySizeBody(id, def), err
}
