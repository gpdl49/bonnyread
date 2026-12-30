package movie

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func writeReleaseDecisions(ctx context.Context, tx *store.Tx, movie *catalogrow.Movie, source releasedecision.Source, indexerID string, releases []model.Release) error {
	for _, release := range releases {
		if err := writeReleaseDecision(ctx, tx, movie, source, indexerID, release, nil); err != nil {
			return err
		}
	}
	return nil
}

func writeReleaseDecision(ctx context.Context, tx *store.Tx, movie *catalogrow.Movie, source releasedecision.Source, indexerID string, release model.Release, downloadID *string) error {
	identity := downloads.BlockIdentity(release.ID, indexerID)
	return evaluation.WriteReleaseDecision(ctx, tx, movie.ID, movie.Slot, identity.Key, source, identity.Indexer, release, downloadID)
}
