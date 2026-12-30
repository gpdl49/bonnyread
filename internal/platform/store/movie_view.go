package store

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// MovieCount counts the movies in the library.
func MovieCount(ctx context.Context, client *ent.Client) (int, error) {
	return catalogrow.MovieCount(ctx, client)
}
