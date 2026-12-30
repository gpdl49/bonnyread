package app

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/platform/jobs"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func jobAnd(parts ...jobs.Predicate) jobs.Predicate { return jobPredicate(" AND ", parts...) }
func jobOr(parts ...jobs.Predicate) jobs.Predicate  { return jobPredicate(" OR ", parts...) }

func jobPredicate(join string, parts ...jobs.Predicate) jobs.Predicate {
	var sql []string
	var args []any
	for _, part := range parts {
		sql = append(sql, "("+part.SQL+")")
		args = append(args, part.Args...)
	}
	return jobs.Predicate{SQL: strings.Join(sql, join), Args: args}
}

func jobWhere(sql string, args ...any) jobs.Predicate { return jobs.Predicate{SQL: sql, Args: args} }

func jobIn(column string, values []string) jobs.Predicate {
	if len(values) == 0 {
		return jobWhere("1=0")
	}
	args := make([]any, len(values))
	for i, value := range values {
		args[i] = value
	}
	return jobWhere(column+" IN (?"+strings.Repeat(",?", len(values)-1)+")", args...)
}

const jobTVSearchRoot = `SELECT ts.root_folder_id FROM tv_searches v
	JOIN item_slots i ON i.id=v.item_slot_id JOIN title_slots ts ON ts.id=i.title_slot_id
	WHERE v.id=jobs.target_id`

const jobTVDownloadRoot = `SELECT ts.root_folder_id FROM download_targets d
	JOIN item_slots i ON i.id=d.item_slot_id JOIN title_slots ts ON ts.id=i.title_slot_id
	JOIN items e ON e.id=i.item_id AND e.kind='episode'
	WHERE d.download_id=jobs.target_id`

const jobSeasonRoot = `SELECT ts.root_folder_id FROM title_slots ts
	JOIN titles t ON t.id=ts.title_id JOIN entities e ON e.parent_id=t.entity_id
	WHERE CAST(ts.id AS TEXT)=jobs.placement_id AND CAST(e.id AS TEXT)=jobs.target_id
	AND ts.root_folder_id=jobs.root_id AND e.kind='season' AND t.media_kind='tv'`

func jobLibraryScope(scope access.Scope, kind, roots string) jobs.Predicate {
	all, groups := scope.LibraryGroups(kind)
	// Even for an unscoped grant, require a resolvable target for scoped jobs.
	exists := jobWhere("EXISTS (" + roots + ")")
	if all {
		return exists
	}
	in := jobIn("g.library_group_id", groups)
	return jobWhere("EXISTS (SELECT 1 FROM library_group_members g WHERE g.root_folder_id IN ("+roots+") AND "+in.SQL+")", in.Args...)
}

func (app *App) jobAccess(ctx context.Context, catalog *ent.Client, p access.Principal) (visible, cancel jobs.Predicate, err error) {
	origin := []jobs.Predicate{jobWhere("1=0")}
	for _, permission := range []string{"library:create", tvSearchPermission, tvGrabPermission, tvImportPermission} {
		if !p.Can(permission) {
			continue
		}
		scope := access.ScopeFilter(p, permission)
		movieFilter, none, scopeErr := movieScopeFilter(ctx, catalog, scope)
		if scopeErr != nil {
			return visible, cancel, scopeErr
		}
		movie := jobWhere("1=0")
		if movieFilter == nil && !none {
			movie = jobWhere("EXISTS (SELECT 1 FROM items i WHERE CAST(i.id AS TEXT)=jobs.item_id AND i.kind='movie')")
		} else if movieFilter != nil {
			rows, err := catalog.Item.Query().Where(movieFilter).IDs(ctx)
			if err != nil {
				return visible, cancel, err
			}
			ids := make([]string, 0, len(rows))
			for _, id := range rows {
				ids = append(ids, strconv.FormatInt(id, 10))
			}
			slices.Sort(ids)
			movie = jobIn("item_id", ids)
		}
		movie = jobAnd(jobWhere("job_type IN ('search','submit','reindex')"), movie)
		tv := jobOr(
			jobAnd(jobWhere("job_type='tv_search'"), jobLibraryScope(scope, access.KindTV, jobTVSearchRoot)),
			jobAnd(jobWhere("job_type IN ('tv_submit','tv_import','tv_pack_submission')"), jobLibraryScope(scope, access.KindTV, jobTVDownloadRoot)),
			jobAnd(jobWhere("job_type='tv_season_search'"), jobLibraryScope(scope, access.KindTV, jobSeasonRoot)),
		)
		origin = append(origin, jobAnd(jobWhere("permission=? AND creator<>'' AND kind IN ('first_live','tv_pack_submission')", permission), jobOr(movie, tv)))
		if permission == tvImportPermission {
			origin = append(origin, jobAnd(jobWhere("permission=? AND creator<>'' AND kind='library_scan'", permission),
				jobOr(
					jobLibraryScope(scope, access.KindMovie, "SELECT id FROM root_folders WHERE id=jobs.target_id AND media_kind='movie'"),
					jobLibraryScope(scope, access.KindTV, "SELECT id FROM root_folders WHERE id=jobs.target_id AND media_kind='tv'"),
				)))
		}
	}
	for _, permission := range []string{"profile:update", "profile:execute:publish", "profile:manage", "settings:manage", "system:manage", "import_list:execute", "indexer:update"} {
		if p.Can(permission) {
			origin = append(origin, jobWhere("permission=? AND creator<>''", permission))
		}
	}
	var requestRights []jobs.Predicate
	predicate, args := requestListPredicate(p, access.ScopeFilter(p, "request:read"))
	requestRead := jobWhere(predicate, args...)
	for _, permission := range []string{"request:create", "request:approve"} {
		predicate, args := requestListPredicate(p, access.ScopeFilter(p, permission))
		requestRights = append(requestRights, jobAnd(jobWhere("jobs.permission=? AND jobs.creator<>''", permission), jobWhere(predicate, args...)))
	}
	if p.Can("system:read:jobs") {
		requestRights = append(requestRights, jobWhere("1=1"))
	}
	requestVisible := jobWhere("1=0")
	if len(requestRights) > 0 {
		f := jobAnd(requestRead, jobOr(requestRights...))
		requestVisible = jobWhere("kind='request_fulfil' AND EXISTS (SELECT 1"+requestFrom+
			"WHERE r.origin='user_request' AND CAST(r.id AS TEXT)=jobs.target_id AND "+f.SQL+")", f.Args...)
	}
	originRights := jobOr(origin...)
	seasonVisible := jobAnd(jobWhere("kind='first_live' AND job_type='tv_season_search' AND creator=?", p.UserID), originRights)
	generalRights := originRights
	if p.Can("system:read:jobs") {
		generalRights = jobWhere("1=1")
	}
	general := jobAnd(jobWhere("kind<>'request_fulfil' AND (kind<>'first_live' OR job_type<>'tv_season_search')"), generalRights)
	cancel = originRights
	if p.Can("system:manage") {
		cancel = jobWhere("1=1")
	}
	return jobOr(general, requestVisible, seasonVisible), cancel, nil
}

// Job attribution comes from the creating request, never the configured owner
// or the user who started an earlier workflow step.
func workflowJobMetadata(ctx context.Context, args workArgs) []byte {
	operation := httpapi.RequestMetaFrom(ctx).Operation
	var permission string
	switch operation {
	case "createSearch", "createTVEpisodeSearch", "createTVSeasonSearch":
		if args.Action == "search" || args.Action == tvSearchAction || args.Action == tvSeasonSearchAction {
			permission = tvSearchPermission
		}
	case "monitorMovie":
		if args.Action == "search" {
			permission = "library:create"
		}
	case "grabRelease", "grabTVRelease":
		if args.Action == "submit" || args.Action == tvSubmitAction {
			permission = tvGrabPermission
		}
	case "reindexLibrary", "retryTVImport":
		if args.Action == "reindex" || args.Action == tvImportAction {
			permission = tvImportPermission
		}
	}
	return jobOriginMetadata(ctx, permission, "")
}

func jobOriginMetadata(ctx context.Context, permission, target string) []byte {
	creator := requestPrincipal(ctx).UserID
	if creator == "" || permission == "" {
		return nil
	}
	raw, _ := json.Marshal(map[string]string{"job_creator": creator, "job_permission": permission, "job_target_id": target})
	return raw
}
