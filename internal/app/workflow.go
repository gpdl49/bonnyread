package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
)

const observationDelay = movie.ObservationDelay

// R8d removes this fixture binding with the legacy attempt.
func (work attempt) inspectImportPayload(ctx context.Context, id, storage string) (placement.Effect, error) {
	return work.movieAttempt().InspectImportPayload(ctx, id, storage)
}
