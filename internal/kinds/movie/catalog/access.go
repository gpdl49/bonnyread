package catalog

import (
	"context"
	"slices"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
)

// movieRootFolders are the RootFolders a movie belongs to: those holding its
// files and, for the monitored movie, the default import root it imports to.
func movieRootFolders(ctx context.Context, client *ent.Client, m *store.Movie) ([]string, error) {
	files, err := store.MovieFilesOf(ctx, client, m.ID)
	if err != nil {
		return nil, err
	}
	roots := make([]string, 0, len(files)+1)
	for _, file := range files {
		roots = append(roots, file.RootFolderID)
	}
	if m.Monitored {
		root, err := libraryroots.DefaultMovieRoot(ctx, client)
		if err != nil && !ent.IsNotFound(err) {
			return nil, err
		}
		if root != nil {
			roots = append(roots, root.ID)
		}
	}
	slices.Sort(roots)
	return slices.Compact(roots), nil
}

func movieTarget(ctx context.Context, client *ent.Client, m *store.Movie) (access.Target, error) {
	roots, err := movieRootFolders(ctx, client, m)
	if err != nil {
		return access.Target{}, err
	}
	groups, err := identity.RootLibraryGroups(ctx, client, roots)
	return access.Target{Kind: access.KindMovie, LibraryGroups: groups}, err
}

// authorizeMovie checks permission on one movie (IAM-060).
func authorizeMovie(ctx context.Context, client *ent.Client, permission string, m *store.Movie) error {
	if all, _ := access.ScopeFilter(requestPrincipal(ctx), permission).LibraryGroups(access.KindMovie); all {
		return nil
	}
	target, err := movieTarget(ctx, client, m)
	if err != nil {
		return err
	}
	return authorizeTarget(ctx, permission, target)
}

// rootTarget is the target of a row that will be placed in root.
func rootTarget(ctx context.Context, client *ent.Client, root string) (access.Target, error) {
	groups, err := identity.RootLibraryGroups(ctx, client, []string{root})
	return access.Target{Kind: access.KindMovie, LibraryGroups: groups}, err
}

// rootsInScope reports the RootFolders whose movie rows are in scope: all,
// or the listed roots.
func rootsInScope(ctx context.Context, client *ent.Client, scope access.Scope) (all bool, roots []string, err error) {
	all, groups := scope.LibraryGroups(access.KindMovie)
	if all {
		return true, nil, nil
	}
	roots, err = identity.GroupRootFolders(ctx, client, groups)
	return false, roots, err
}

// movieScopeFilter is ScopeFilter as a movie query predicate (IAM-060). It
// returns nil when every movie is in scope and none=true when no movie is.
func movieScopeFilter(ctx context.Context, client *ent.Client, scope access.Scope) (filter predicate.Item, none bool, err error) {
	all, roots, err := rootsInScope(ctx, client, scope)
	if err != nil || all {
		return nil, false, err
	}
	if len(roots) == 0 {
		return nil, true, nil
	}
	files, err := store.MovieFiles(ctx, client, catalogfile.RootFolderIDIn(roots...))
	if err != nil {
		return nil, false, err
	}
	ids := make([]int64, 0, len(files))
	for _, file := range files {
		ids = append(ids, file.ItemID)
	}
	filters := []predicate.Item{item.IDIn(ids...)}
	root, err := libraryroots.DefaultMovieRoot(ctx, client)
	if err != nil && !ent.IsNotFound(err) {
		return nil, false, err
	}
	if root != nil && slices.Contains(roots, root.ID) {
		monitored, err := store.MonitoredMovies(ctx, client)
		if err != nil {
			return nil, false, err
		}
		for _, movie := range monitored {
			filters = append(filters, item.IDEQ(movie.ID))
		}
	}
	return item.Or(filters...), false, nil
}

// moviesInScope returns the ids of movies in the request principal's scope
// for permission, or all=true.
func moviesInScope(ctx context.Context, client *ent.Client, permission string) (all bool, ids map[int64]bool, err error) {
	filter, none, err := movieScopeFilter(ctx, client, access.ScopeFilter(requestPrincipal(ctx), permission))
	if err != nil || (filter == nil && !none) {
		return !none && err == nil, nil, err
	}
	ids = map[int64]bool{}
	if none {
		return false, ids, nil
	}
	list, err := store.Movies(ctx, client, filter)
	for _, row := range list {
		ids[row.ID] = true
	}
	return false, ids, err
}
