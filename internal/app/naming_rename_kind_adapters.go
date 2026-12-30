package app

import (
	"context"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func renameScope(ctx context.Context, catalog *ent.Client) (func(namingsvc.RenamePlanEntry) bool, error) {
	allMovies, movies, err := moviesInScope(ctx, catalog, "library:read")
	if err != nil {
		return nil, err
	}
	scope := access.ScopeFilter(requestPrincipal(ctx), "library:read")
	allTV, groups := scope.LibraryGroups(access.KindTV)
	tvRoots := map[string]bool{}
	if !allTV {
		roots, err := identity.GroupRootFolders(ctx, catalog, groups)
		if err != nil {
			return nil, err
		}
		for _, root := range roots {
			tvRoots[root] = true
		}
	}
	return func(entry namingsvc.RenamePlanEntry) bool {
		if entry.Kind == namingsvc.RenamePlanEntryTV {
			return allTV || tvRoots[entry.RootId]
		}
		return allMovies || movies[int64(entry.MovieId)]
	}, nil
}
