package housekeeping

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// TMDbTermsTask is the daily TMDb terms sweep (MET-066, MET-104).
const TMDbTermsTask = "metadata.tmdb_terms"

// CoverEvictor removes TMDb images from the media-cover cache. Nil means no
// cover cache exists on this node, so there is nothing to evict.
type CoverEvictor interface {
	EvictTMDbImages(ctx context.Context, paths []string) error
}

// TMDbTermsSweep purges the TMDb descriptions, ratings, certification text and
// image references of every cached TMDb document past its 180-day deadline,
// and evicts the referenced images, keeping ids, titles, years, release dates
// and user state (MET-065–MET-067). Refresh roots past their deadline become
// due now; a later full refresh restores the purged fields. Library rows hold
// no TMDb-derived copies yet (MET-069), so documents and cached images are the
// whole scope.
func TMDbTermsSweep(ctx context.Context, db *store.Store, covers CoverEvictor, now time.Time) (Result, error) {
	purged, err := db.PurgeExpiredMetadataDocs(ctx, string(tmdb.SourceID), now, tmdb.PurgeDocument)
	if covers != nil {
		for _, doc := range purged {
			if len(doc.Images) == 0 {
				continue
			}
			if evictErr := covers.EvictTMDbImages(ctx, doc.Images); evictErr != nil && err == nil {
				err = evictErr
			}
		}
	}
	return Result{Deleted: len(purged)}, err
}
