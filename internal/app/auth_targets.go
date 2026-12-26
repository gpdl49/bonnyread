package app

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/store/ent/librarygroupmember"
	"github.com/gpdl49/bonnyread/internal/store/ent/movie"
	"github.com/gpdl49/bonnyread/internal/store/ent/predicate"
)

var _ httpapi.EventScope = (*App)(nil)

// scopeDenied is a 403 from Authorize raised inside a transaction. The
// transaction rolls back, then Execute records the denial (IAM-091) and
// answers 403 forbidden; recording it inside the write transaction would
// need a second writer.
type scopeDenied struct {
	permission string
	detail     string
}

func (e *scopeDenied) Error() string { return e.detail }

// requestPrincipal is the principal of the API request ctx belongs to. Calls
// without one (no HTTP request) have no permissions, so scope checks fail
// closed.
func requestPrincipal(ctx context.Context) httpapi.Principal {
	principal := httpapi.RequestMetaFrom(ctx).Principal
	if !principal.Authenticated() {
		principal.Assignments = []httpapi.Assignment{}
		principal.Grants = nil
	}
	return principal
}

// authorizeTarget applies httpapi.Authorize for the request principal. A 404
// is returned as is; a 403 becomes a scopeDenied for the caller to record.
func authorizeTarget(ctx context.Context, permission string, target httpapi.Target) error {
	err := httpapi.Authorize(requestPrincipal(ctx), permission, &target)
	var p *httpapi.Problem
	if errors.As(err, &p) && p.Status == 403 {
		return &scopeDenied{permission: permission, detail: p.Detail}
	}
	return err
}

// recordScopeDenied turns a scopeDenied into an audited 403 (IAM-091).
func (app *App) recordScopeDenied(ctx context.Context, err error) error {
	var denied *scopeDenied
	if !errors.As(err, &denied) {
		return err
	}
	if err := app.AuditDenied(ctx, httpapi.RequestMetaFrom(ctx).Operation, denied.permission); err != nil {
		return err
	}
	return problem(403, "forbidden", denied.detail)
}

// recordRequestDenied audits a request permission denial and returns err
// unchanged, keeping its code. Call it after the transaction has rolled back:
// the audit entry needs its own.
func (app *App) recordRequestDenied(ctx context.Context, operation string, err error) error {
	var denied *httpapi.PermissionDenied
	if !errors.As(err, &denied) {
		return err
	}
	if err := app.AuditDenied(ctx, operation, denied.Permission); err != nil {
		return err
	}
	return err
}

// rootLibraryGroups returns the library groups containing any of the roots,
// the library-group dimension of rows placed in them (IAM-064).
func rootLibraryGroups(ctx context.Context, client *ent.Client, roots []string) ([]string, error) {
	if len(roots) == 0 {
		return nil, nil
	}
	groups, err := client.LibraryGroupMember.Query().Where(librarygroupmember.RootFolderIDIn(roots...)).
		Select(librarygroupmember.FieldLibraryGroupID).Strings(ctx)
	if err != nil {
		return nil, err
	}
	slices.Sort(groups)
	return slices.Compact(groups), nil
}

// groupRootFolders returns the root folders of the library groups.
func groupRootFolders(ctx context.Context, client *ent.Client, groups []string) ([]string, error) {
	if len(groups) == 0 {
		return nil, nil
	}
	roots, err := client.LibraryGroupMember.Query().Where(librarygroupmember.LibraryGroupIDIn(groups...)).
		Select(librarygroupmember.FieldRootFolderID).Strings(ctx)
	if err != nil {
		return nil, err
	}
	slices.Sort(roots)
	return slices.Compact(roots), nil
}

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
		root, err := defaultMovieRoot(ctx, client)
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

func movieTarget(ctx context.Context, client *ent.Client, m *store.Movie) (httpapi.Target, error) {
	roots, err := movieRootFolders(ctx, client, m)
	if err != nil {
		return httpapi.Target{}, err
	}
	groups, err := rootLibraryGroups(ctx, client, roots)
	return httpapi.Target{Kind: httpapi.KindMovie, LibraryGroups: groups}, err
}

// authorizeMovie checks permission on one movie (IAM-060).
func authorizeMovie(ctx context.Context, client *ent.Client, permission string, m *store.Movie) error {
	if all, _ := httpapi.ScopeFilter(requestPrincipal(ctx), permission).LibraryGroups(httpapi.KindMovie); all {
		return nil
	}
	target, err := movieTarget(ctx, client, m)
	if err != nil {
		return err
	}
	return authorizeTarget(ctx, permission, target)
}

// rootTarget is the target of a row that will be placed in root.
func rootTarget(ctx context.Context, client *ent.Client, root string) (httpapi.Target, error) {
	groups, err := rootLibraryGroups(ctx, client, []string{root})
	return httpapi.Target{Kind: httpapi.KindMovie, LibraryGroups: groups}, err
}

// rootsInScope reports the RootFolders whose movie rows are in scope: all,
// or the listed roots.
func rootsInScope(ctx context.Context, client *ent.Client, scope httpapi.Scope) (all bool, roots []string, err error) {
	all, groups := scope.LibraryGroups(httpapi.KindMovie)
	if all {
		return true, nil, nil
	}
	roots, err = groupRootFolders(ctx, client, groups)
	return false, roots, err
}

// movieScopeFilter is ScopeFilter as a movie query predicate (IAM-060). It
// returns nil when every movie is in scope and none=true when no movie is.
func movieScopeFilter(ctx context.Context, client *ent.Client, scope httpapi.Scope) (filter predicate.Movie, none bool, err error) {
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
	filters := []predicate.Movie{movie.ItemIDIn(ids...)}
	root, err := defaultMovieRoot(ctx, client)
	if err != nil && !ent.IsNotFound(err) {
		return nil, false, err
	}
	if root != nil && slices.Contains(roots, root.ID) {
		monitored, err := store.MonitoredMovie(ctx, client)
		if err != nil && !ent.IsNotFound(err) {
			return nil, false, err
		}
		if monitored != nil {
			filters = append(filters, movie.ItemIDEQ(monitored.ID))
		}
	}
	return movie.Or(filters...), false, nil
}

// moviesInScope returns the ids of movies in the request principal's scope
// for permission, or all=true.
func moviesInScope(ctx context.Context, client *ent.Client, permission string) (all bool, ids map[int64]bool, err error) {
	filter, none, err := movieScopeFilter(ctx, client, httpapi.ScopeFilter(requestPrincipal(ctx), permission))
	if err != nil || (filter == nil && !none) {
		return !none && err == nil, nil, err
	}
	ids = map[int64]bool{}
	if none {
		return false, ids, nil
	}
	list, err := client.Movie.Query().Where(filter, movie.ItemIDNotNil()).All(ctx)
	for _, row := range list {
		ids[*row.ItemID] = true
	}
	return false, ids, err
}

// EventVisible hides `resource.changed` events about movies, downloads and TV
// downloads outside the stream principal's scope (IAM-064, IAM-067). Other
// events are not about scoped rows.
func (app *App) EventVisible(ctx context.Context, principal httpapi.Principal, event httpapi.Event) (bool, error) {
	if isScanEvent(event.Type) {
		return app.scanEventVisible(ctx, principal, event)
	}
	if event.Type != "resource.changed" && event.Type != downloadProgressKind {
		return true, nil
	}
	var change struct {
		Resource string `json:"resource"`
		ID       string `json:"id"`
	}
	if err := json.Unmarshal(event.Data, &change); err != nil {
		return false, nil
	}
	switch change.Resource {
	case "download":
		all, _ := httpapi.ScopeFilter(principal, "activity:read").LibraryGroups(httpapi.KindMovie)
		return all, nil
	case "tv_download":
		// The same scope as listTVDownloads.
		return httpapi.ScopeFilter(principal, "activity:read").Contains(httpapi.Target{Kind: httpapi.KindTV}), nil
	case "item":
		scope := httpapi.ScopeFilter(principal, "library:read")
		if all, _ := scope.LibraryGroups(httpapi.KindMovie); all {
			return true, nil
		}
		id, err := strconv.ParseInt(change.ID, 10, 64)
		if err != nil {
			return false, nil
		}
		m, err := store.MovieByID(ctx, app.store.Catalog, id)
		if ent.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		target, err := movieTarget(ctx, app.store.Catalog, m)
		return err == nil && scope.Contains(target), err
	}
	return true, nil
}
