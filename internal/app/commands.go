package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// R8c switches the remaining TV callers to workflow.Args.
type workArgs = workflow.Args

// Execute runs a workflow operation. Operations on movies check the
// operation's permission against the movie's scope (IAM-060); a denial that
// a transaction raised is recorded after it rolled back.
func (app *App) Execute(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	reply, err := app.execute(ctx, call)
	if err != nil {
		return httpapi.Reply{}, app.recordScopeDenied(ctx, tvProblem(err))
	}
	return reply, nil
}

func (app *App) execute(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	switch call.Operation {
	case "getMeta":
		meta, err := app.serverMeta(ctx)
		if err != nil {
			return httpapi.Reply{}, err
		}
		return response(200, meta)
	case "listItems":
		return app.listItems(ctx, call)
	case "searchMovieMetadata":
		return app.searchMovieMetadata(ctx, call.MetadataQuery)
	case "searchTVMetadata":
		return app.searchTVMetadata(ctx, call.MetadataQuery)
	case "listTVSeries":
		return app.listTVSeries(ctx, call)
	case "addTVSeries":
		return app.addTVSeries(ctx, call.MetadataID)
	case "getTVSeriesDetails":
		return app.getTVSeriesDetails(ctx, call.SeriesID)
	case "refreshTVSeries":
		return app.refreshTVSeries(ctx, call.SeriesID)
	case "setTVSeriesType":
		return app.setTVSeriesType(ctx, call.SeriesID, call.SeriesType)
	case "setTVEpisodeMonitoring":
		return app.setTVEpisodeMonitoring(ctx, call.SeriesID, call.EpisodeID, call.Monitored)
	case "listTVWanted":
		return app.listTVWanted(ctx, call)
	case "getJob":
		return app.getJob(ctx, call)
	case "listJobs":
		return app.listJobs(ctx, call)
	case "cancelJob":
		return app.cancelJob(ctx, call)
	case "previewSettings":
		return app.previewSettings(ctx, call.SettingsSource)
	case "scanLibraryAdoption":
		return app.scanLibraryAdoption(ctx)
	case "confirmLibraryAdoption":
		return app.confirmLibraryAdoption(ctx, call.Adoption)
	case "listDownloads":
		return app.listDownloads(ctx, call)
	case "listTVPackReservations":
		return app.listTVPackReservations(ctx, call)
	case "listTVDownloads":
		return app.listTVDownloads(ctx, call)
	case "listSearchResults":
		return app.searchResults(ctx, call)
	case "getTVSeasonSearch":
		return app.getTVSeasonSearch(ctx, call.JobID)
	case "listTVSearchResults":
		return app.tvSearchResults(ctx, call)
	case "monitorMovie", "createSearch", "createTVEpisodeSearch", "createTVSeasonSearch", "grabRelease", "grabTVRelease", "grabTVSeasonPack", "retryTVImport", "retryTVPackReservation", "reindexLibrary", "failDownload", "removeDownload", "ignoreDownload":
		return app.mutate(ctx, call)
	default:
		return httpapi.Reply{}, problem(404, "not_found", "Operation not found")
	}
}

func (app *App) mutate(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	var movie acquisition.Movie
	var metadataErr error
	var clientSpace evaluate.Space
	if call.Operation == "grabRelease" {
		clientSpace = app.downloadSpace(ctx)
		ctx = app.withTorrentSpace(ctx)
	}
	if call.Operation == "monitorMovie" {
		if strings.HasPrefix(call.MetadataID, "tmdb:") {
			if err := authorizeMovieMonitor(ctx, app.store.Catalog); err != nil {
				return httpapi.Reply{}, err
			}
		}
		movie, metadataErr = app.lookupMovie(ctx, call.MetadataID)
	}
	// R8d composes the kind command bindings at the API edge.
	reply, err := workflow.RunCommand(ctx, app.auditTransact, func(ctx context.Context, tx *store.Tx) (workflow.Command, error) {
		var tvSlot *ent.ItemSlot
		var tvSearch *ent.TVSearch
		var seasonArgs workArgs
		var pack *ent.Download
		var seasonJob *rivertype.JobRow
		if call.Operation == "createTVEpisodeSearch" {
			var err error
			tvSlot, err = app.tvSearch().EpisodeSearchSlot(ctx, tx.Catalog, call.SeriesID, call.EpisodeID)
			if err != nil {
				return workflow.Command{}, err
			}
		}
		if call.Operation == "createTVSeasonSearch" {
			var err error
			seasonArgs, err = app.tvSearch().SeasonSearchArgs(ctx, tx.Catalog, call.SeriesID, call.SeasonID, requestPrincipal(ctx).UserID)
			if err != nil {
				return workflow.Command{}, err
			}
			call = scopeTVSeasonReplay(call, seasonArgs)
		}
		if call.Operation == "grabTVRelease" {
			var err error
			tvSearch, err = app.tvSearch().AuthorizedSearch(ctx, tx.Catalog, tv.GrabPermission, call.SearchID)
			if err != nil {
				return workflow.Command{}, err
			}
		}
		if call.Operation == "grabTVSeasonPack" {
			var err error
			seasonJob, err = app.authorizeTVPackGrabJob(ctx, tx, call.JobID)
			if err != nil {
				return workflow.Command{}, err
			}
		}
		if call.Operation == "retryTVImport" {
			if err := app.tvSearch().AuthorizeImportRetry(ctx, tx.Catalog, call.DownloadID); err != nil {
				return workflow.Command{}, err
			}
		}
		if isDownloadAction(call.Operation) {
			if err := authorizeDownloadAction(ctx, tx.Catalog, call.DownloadID); err != nil {
				return workflow.Command{}, err
			}
		}
		if call.Operation == "retryTVPackReservation" {
			var err error
			pack, err = app.authorizeTVPackRetry(ctx, tx, call.ReservationID)
			if err != nil {
				return workflow.Command{}, err
			}
		}
		return workflow.Command{
			IdempotencyKey: call.IdempotencyKey,
			RequestHash:    call.RequestHash,
			Apply: func(ctx context.Context, tx *store.Tx, audit *identity.AuditSink) (workflow.Reply, error) {
				var reply httpapi.Reply
				var err error
				switch call.Operation {
				case "monitorMovie":
					reply, err = app.monitorMovie(ctx, tx, movie, call.SearchOnAdd, metadataErr)
				case "createSearch":
					reply, err = app.createSearch(ctx, tx, call.ItemID)
				case "createTVEpisodeSearch":
					reply, err = app.createTVEpisodeSearch(ctx, tx, tvSlot)
				case "createTVSeasonSearch":
					reply, err = app.createTVSeasonSearch(ctx, tx, seasonArgs)
				case "grabRelease":
					reply, err = app.grab(ctx, tx, call.SearchID, call.ResultID, clientSpace)
				case "grabTVRelease":
					reply, err = app.grabTVRelease(ctx, tx, tvSearch, call.ResultID)
				case "grabTVSeasonPack":
					reply, err = app.grabTVSeasonPack(ctx, tx, seasonJob, call.ResultID)
				case "retryTVImport":
					reply, err = app.retryTVImport(ctx, tx, audit, call.DownloadID, call.Version)
				case "retryTVPackReservation":
					reply, err = app.retryTVPackReservation(ctx, tx, audit, pack, call.Version)
				case "reindexLibrary":
					reply, err = app.reindex(ctx, tx)
				case "failDownload", "removeDownload", "ignoreDownload":
					reply, err = app.downloadAction(ctx, tx, audit, call)
				}
				return workflow.Reply(reply), err
			},
		}, nil
	})
	if err == workflow.ErrIdempotencyKeyReused {
		err = problem(422, workflow.ErrIdempotencyKeyReused.Error(), "This idempotency key was used for another request")
	}
	switch call.Operation {
	case "createSearch", "grabRelease", "reindexLibrary":
		err = movieProblem(err)
	}
	return httpapi.Reply(reply), err
}

// R8d moves this HTTP principal and reply binding to the API edge.
func authorizeMovieMonitor(ctx context.Context, catalog *ent.Client) error {
	return httpapi.AccessProblem(movie.AuthorizeMonitor(ctx, catalog, requestPrincipal(ctx)))
}

func (app *App) monitorMovie(ctx context.Context, tx *store.Tx, input acquisition.Movie, searchOnAdd bool, providerErr error) (httpapi.Reply, error) {
	row, err := app.movieCatalogue().Monitor(ctx, tx, requestPrincipal(ctx), input, searchOnAdd, providerErr)
	if err != nil {
		return httpapi.Reply{}, movieProblem(err)
	}
	return response(201, itemBody(row, nil))
}

// R8d moves these request and response bindings to the API edge.
func (app *App) createSearch(ctx context.Context, tx *store.Tx, itemID string) (httpapi.Reply, error) {
	id, err := app.movieSearch().Create(ctx, tx, requestPrincipal(ctx), itemID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return response(202, map[string]string{"searchId": id})
}

func (app *App) grab(ctx context.Context, tx *store.Tx, searchID, resultID string, clientSpace evaluate.Space) (httpapi.Reply, error) {
	job, err := app.movieSearch().Grab(ctx, tx, requestPrincipal(ctx), searchID, resultID, clientSpace)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return acceptedJob(job)
}

// errReleaseBlocked and errDownloadExists are the grab refusals that
// interactive grab returns as problems and automatic grab records as
// decisions.
var (
	errTorrentNotConfigured = problem(409, "protocol_unsupported", "A torrent download client is required for this release.")
	errReleaseBlocked       = problem(422, "release_blocklisted", "This release is on the blocklist")
	errDownloadExists       = problem(409, "conflict", "A Download already tracks this release")
)

// R8d moves this job reply binding to the API edge.
func (app *App) reindex(ctx context.Context, tx *store.Tx) (httpapi.Reply, error) {
	job, err := app.movieSearch().EnqueueReindex(ctx, tx, requestPrincipal(ctx))
	if err != nil {
		return httpapi.Reply{}, err
	}
	return acceptedJob(job)
}

// R8d removes this enqueue bridge after R8c moves the remaining TV callers.
func (app *App) enqueue(ctx context.Context, tx *store.Tx, args workArgs, delay time.Duration) (*rivertype.JobRow, error) {
	return workflow.Enqueue(ctx, app.store, tx, args, delay, func(args workflow.Args) []byte {
		return workflowJobMetadata(ctx, args)
	})
}

func acceptedJob(job *rivertype.JobRow) (httpapi.Reply, error) {
	reply, err := response(202, jobBody(job))
	reply.Location = "/api/v1/jobs/" + strconv.FormatInt(job.ID, 10)
	return reply, err
}

func response(status int, body any) (httpapi.Reply, error) {
	raw, err := json.Marshal(body)
	return httpapi.Reply{Status: status, Body: raw}, err
}

func publishChange(ctx context.Context, tx *store.Tx, topic, kind, id, action string, version int64) error {
	return store.PublishChange(ctx, tx, topic, kind, id, action, version)
}

func appJobState(state rivertype.JobState) string {
	return workflow.JobState(state)
}

func jobBody(job *rivertype.JobRow) map[string]any {
	var args workArgs
	_ = json.Unmarshal(job.EncodedArgs, &args)
	var metadata struct {
		Creator string `json:"job_creator"`
	}
	_ = json.Unmarshal(job.Metadata, &metadata)
	return map[string]any{
		"id": strconv.FormatInt(job.ID, 10), "type": args.Action, "state": appJobState(job.State),
		"createdAt": job.CreatedAt.UTC(), "startedAt": job.AttemptedAt, "finishedAt": job.FinalizedAt, "createdBy": metadata.Creator,
		"target": map[string]string{"type": workflow.JobTargetKind(args), "id": args.Target}, "progress": map[string]any{},
	}
}

// R8d moves the catalogue response projection to the API edge.
func (app *App) listItems(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	bodies := []map[string]any{}
	err := movie.VisitItems(ctx, app.store.Catalog, requestPrincipal(ctx), func(item *catalogrow.Movie, files []catalogrow.MovieFile) error {
		body, err := catalogItemBody(ctx, app.store.Catalog, item, files)
		if err != nil {
			return err
		}
		bodies = append(bodies, body)
		return nil
	})
	if err != nil {
		return httpapi.Reply{}, err
	}
	return page(call, "items", bodies)
}

func itemBody(movie *catalogrow.Movie, files []catalogrow.MovieFile) map[string]any {
	paths := make([]map[string]any, 0, len(files))
	for _, file := range files {
		source := catalogfile.SourceImport
		if file.Source != nil {
			source = *file.Source
		}
		paths = append(paths, map[string]any{"path": file.Path, "source": source, "sizeBytes": file.SizeBytes})
	}
	body := map[string]any{"id": movie.APIID(), "metadataId": movie.MetadataID, "title": movie.Title, "year": movie.Year, "slot": movie.Slot, "monitored": movie.Monitored, "files": paths}
	if movie.TitleID != 0 {
		body["titleId"] = strconv.FormatInt(movie.TitleID, 10)
	}
	return body
}

// R8d moves download response projection to the API edge.
func (app *App) listDownloads(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	views, err := movie.DownloadViews(ctx, app.store.Catalog, requestPrincipal(ctx))
	if err != nil {
		return httpapi.Reply{}, err
	}
	bodies := make([]map[string]any, 0, len(views))
	for _, view := range views {
		row := view.Row
		// A movie Download's item is its target's item (DLD-047).
		itemID := ""
		if len(row.Edges.Targets) > 0 {
			itemID = strconv.FormatInt(row.Edges.Targets[0].ItemID, 10)
		}
		body := map[string]any{"id": row.ID, "itemId": itemID, "phase": row.Phase, "detail": row.Detail, "releaseTitle": row.ReleaseTitle, "version": row.Version}
		if row.ClientID != "" {
			body["clientId"] = row.ClientID
		}
		if row.HeldClientID != "" {
			body["heldClientId"] = row.HeldClientID
		}
		if view.Torrent != nil {
			body["torrent"] = view.Torrent
		}
		if len(view.PolicyClocks) > 0 {
			body["policyClocks"] = view.PolicyClocks
		}
		bodies = append(bodies, body)
	}
	return page(call, "downloads", bodies)
}

// R8d moves search response pagination to the API edge.
func (app *App) searchResults(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	releases, err := app.movieSearch().Results(ctx, requestPrincipal(ctx), call.SearchID, call.IndexerID)
	if err != nil {
		return httpapi.Reply{}, movieProblem(err)
	}
	return page(call, "search:"+call.SearchID+":"+call.IndexerID, searchResultBodies(releases, Slot))
}

func searchResultBodies(releases []model.Release, slot string) []map[string]any {
	// Accepted releases are ranked together across indexers by their stored
	// rank keys (EVL-081); rejected releases follow (EVL-100).
	ranked := evaluation.RankReleases(releases)
	bodies := make([]map[string]any, 0, len(ranked))
	for _, release := range ranked {
		protocol := release.Protocol
		if protocol == "" {
			protocol = model.ProtocolUsenet
		}
		body := map[string]any{
			"id": release.ID, "title": release.Title, "accepted": release.Accepted, "reasons": release.Reasons,
			"slot": slot, "protocol": protocol,
		}
		if release.Evaluation != nil {
			body["evaluation"] = httpapi.EvaluationBody(release)
		}
		bodies = append(bodies, body)
	}
	return bodies
}

func page(call httpapi.Call, scope string, bodies []map[string]any) (httpapi.Reply, error) {
	body, err := pageBody(call, scope, bodies)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return response(http.StatusOK, body)
}

func pageBody(call httpapi.Call, scope string, bodies []map[string]any) (map[string]any, error) {
	start, limit := 0, call.Limit
	if limit < 1 || limit > 500 {
		limit = 50
	}
	if call.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(call.Cursor)
		key, id, ok := strings.Cut(string(raw), "\x00")
		if err != nil || !ok || key != scope {
			return nil, problem(400, "cursor_mismatch", "Cursor does not match this list")
		}
		start = slices.IndexFunc(bodies, func(body map[string]any) bool { return body["id"] == id }) + 1
		if start == 0 {
			return nil, problem(400, "cursor_mismatch", "Cursor is no longer valid")
		}
	}
	end := min(start+limit, len(bodies))
	var next any
	if end < len(bodies) {
		next = base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%s\x00%s", scope, bodies[end-1]["id"]))
	}
	return map[string]any{"items": bodies[start:end], "nextCursor": next}, nil
}

func notFound(err error, detail string) error {
	if ent.IsNotFound(err) {
		return problem(404, "not_found", detail)
	}
	return err
}

func adoptedReadOnly() error {
	return problem(409, "conflict", "This movie is adopted from a read-only library")
}
