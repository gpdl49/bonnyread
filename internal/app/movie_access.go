package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// R8d moves these HTTP principal and error bindings to the API edge.
func authorizeMovie(ctx context.Context, client *ent.Client, permission string, m *catalogrow.Movie) error {
	return httpapi.AccessProblem(moviecatalog.Authorize(ctx, client, requestPrincipal(ctx), permission, m))
}

func rootTarget(ctx context.Context, client *ent.Client, root string) (access.Target, error) {
	return moviecatalog.RootTarget(ctx, client, root)
}

func moviesInScope(ctx context.Context, client *ent.Client, permission string) (bool, map[int64]bool, error) {
	return moviecatalog.InScope(ctx, client, requestPrincipal(ctx), permission)
}
