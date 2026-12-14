package health

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/healthissue"
)

const ResolvedRetention = 7 * 24 * time.Hour

// PruneResolved deletes resolved health issues older than PLT-108 retention.
func PruneResolved(ctx context.Context, catalog *ent.Client, now time.Time) (int, error) {
	cutoff := now.Add(-ResolvedRetention)
	return catalog.HealthIssue.Delete().
		Where(healthissue.ResolvedAtNotNil(), healthissue.ResolvedAtLT(cutoff)).
		Exec(ctx)
}