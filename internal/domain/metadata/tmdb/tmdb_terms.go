package tmdb

import (
	"context"
	"errors"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// TMDbTermsTaskName is the daily TMDb terms sweep (MET-066, MET-104).
const TMDbTermsTaskName = "metadata.tmdb_terms"

// CoverEvictor removes TMDb images from the media-cover cache. Nil means no
// cover cache exists on this node, so there is nothing to evict.
type CoverEvictor interface {
	EvictTMDbImages(ctx context.Context, paths []string) error
}

// TMDbTermsSweep purges the TMDb descriptions, ratings, certification text and
// image references of every cached TMDb document past its 180-day deadline,
// and evicts the referenced images, keeping ids, titles, years, release dates
// and user state (MET-065–MET-067). A later full refresh restores the
// source-owned fields. Image evictions survive failed cache access.
func TMDbTermsSweep(ctx context.Context, db *store.Store, covers CoverEvictor, now time.Time) (housekeeping.Result, error) {
	repo := metadatarepo.New(db)
	purged, err := repo.PurgeExpiredMetadataDocs(ctx, string(SourceID), now, PurgeDocument, covers != nil)
	result := housekeeping.Result{Deleted: len(purged)}
	if covers == nil {
		return result, err
	}
	pending, loadErr := repo.PendingImageEvictions(ctx, string(SourceID))
	if loadErr != nil {
		return result, errors.Join(err, loadErr)
	}
	for _, batch := range pending {
		if evictErr := covers.EvictTMDbImages(ctx, batch.PendingImageEvictions); evictErr != nil {
			err = errors.Join(err, evictErr)
			continue
		}
		err = errors.Join(err, repo.AcknowledgeImageEvictions(ctx, batch))
	}
	return result, err
}

func TMDbTermsTask(db *store.Store, covers CoverEvictor, now func() time.Time) housekeeping.Task {
	return housekeeping.Task{Name: TMDbTermsTaskName, Timeout: 10 * time.Minute, Run: func(ctx context.Context) (housekeeping.Result, error) {
		return TMDbTermsSweep(ctx, db, covers, now())
	}}
}
