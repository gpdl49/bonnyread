package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// targetMovie gives a fixture Download its one target: the movie in its
// slot (D20, DLD-047).
func targetMovie(ctx context.Context, tx *store.Tx, downloadID string, movie *store.Movie) error {
	_, err := downloadrow.AddDownloadTargets(ctx, tx.Catalog, downloadID, movie.ItemSlotID)
	return err
}

// targetMovieID is targetMovie for a movie item id.
func targetMovieID(ctx context.Context, tx *store.Tx, downloadID string, movieID int64) error {
	movie, err := store.MovieByID(ctx, tx.Catalog, movieID)
	if err != nil {
		return err
	}
	return targetMovie(ctx, tx, downloadID, movie)
}
