package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"context"
	"time"

	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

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
		return app.movieAPI().ListItems(ctx, call)
	case "searchMovieMetadata":
		return app.movieAPI().SearchMetadata(ctx, call.MetadataQuery)
	case "searchTVMetadata":
		return app.tvAPI().SearchMetadata(ctx, call.MetadataQuery)
	case "listTVSeries":
		return app.tvAPI().ListSeries(ctx, call)
	case "addTVSeries":
		return app.tvAPI().AddSeries(ctx, call.MetadataID)
	case "getTVSeriesDetails":
		return app.tvAPI().GetSeriesDetails(ctx, call.SeriesID)
	case "refreshTVSeries":
		return app.tvAPI().RefreshSeries(ctx, call.SeriesID)
	case "setTVSeriesType":
		return app.tvAPI().SetSeriesType(ctx, call.SeriesID, call.SeriesType)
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
		return app.movieAPI().ScanAdoption(ctx, app.rootService())
	case "confirmLibraryAdoption":
		return app.movieAPI().ConfirmAdoption(ctx, app.rootService(), call.Adoption)
	case "listDownloads":
		return app.movieAPI().ListDownloads(ctx, call)
	case "listTVPackReservations":
		return app.tvAPI().ListPackReservations(ctx, call)
	case "listTVDownloads":
		return app.tvAPI().ListDownloads(ctx, call)
	case "listSearchResults":
		return app.movieAPI().SearchResults(ctx, call)
	case "getTVSeasonSearch":
		return app.tvAPI().GetSeasonSearch(ctx, call.JobID)
	case "listTVSearchResults":
		return app.tvAPI().SearchResults(ctx, call)
	case "monitorMovie", "setMovieAvailability", "createSearch", "createTVEpisodeSearch", "createTVSeasonSearch", "grabRelease", "grabTVRelease", "grabTVSeasonPack", "retryTVImport", "retryMovieImport", "retryTVPackReservation", "reindexLibrary", "failDownload", "removeDownload", "ignoreDownload":
		return app.commandAPI().Mutate(ctx, call)
	default:
		return httpapi.Reply{}, problem(404, "not_found", "Operation not found")
	}
}

// errReleaseBlocked and errDownloadExists are the grab refusals that
// interactive grab returns as problems and automatic grab records as
// decisions.
var (
	errTorrentNotConfigured = problem(409, "protocol_unsupported", "A torrent download client is required for this release.")
	errReleaseBlocked       = problem(422, "release_blocklisted", "This release is on the blocklist")
	errDownloadExists       = problem(409, "conflict", "A Download already tracks this release")
)

func (app *App) enqueue(ctx context.Context, tx *store.Tx, args workflow.Args, delay time.Duration) (*rivertype.JobRow, error) {
	return workflow.Enqueue(ctx, app.store, tx, args, delay, func(args workflow.Args) []byte {
		return workflowJobMetadata(ctx, args)
	})
}

func publishChange(ctx context.Context, tx *store.Tx, topic, kind, id, action string, version int64) error {
	return store.PublishChange(ctx, tx, topic, kind, id, action, version)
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
func response(status int, body any) (httpapi.Reply, error) { return httpapi.Response(status, body) }

func (app *App) commandAPI() *httpapi.MediaCommands {
	return httpapi.NewMediaCommands(app.movieAPI(), app.tvAPI(), app.auditTransact, app.downloadSpace, app.withTorrentSpace,
		isDownloadAction, authorizeDownloadAction, app.downloadAction)
}
