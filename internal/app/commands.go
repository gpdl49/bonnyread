package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type workArgs struct {
	Action string `json:"action"`
	// ItemID is the movie item (RDM-005); zero for TV actions.
	ItemID    int64  `json:"itemId"`
	Target    string `json:"target"`
	Owner     string `json:"owner"`
	Requester string `json:"requester,omitempty"`
	Automatic bool   `json:"automatic,omitempty"`
	// Backlog marks an automatic search from the backlog lane, which spends
	// the backlog budget class.
	Backlog           bool                  `json:"backlog,omitempty"`
	AfterJobID        int64                 `json:"afterJobId,omitempty"`
	TorrentTarget     string                `json:"torrentTarget,omitempty"`
	TVRequestScope    *tvRequestSearchScope `json:"tvRequestScope,omitempty"`
	TVSeasonPlacement string                `json:"tvSeasonPlacement,omitempty"`
	TVSeasonRoot      string                `json:"tvSeasonRoot,omitempty"`
	// RootID is the root folder of a recorded import whose source a Clean
	// job releases.
	RootID string `json:"rootId,omitempty"`
}

func (workArgs) Kind() string { return "first_live" }

// Execute runs a workflow operation. Operations on movies check the
// operation's permission against the movie's scope (IAM-060); a denial that
// a transaction raised is recorded after it rolled back.
func (app *App) Execute(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	reply, err := app.execute(ctx, call)
	if err != nil {
		return httpapi.Reply{}, app.recordScopeDenied(ctx, err)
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
	var reply httpapi.Reply
	var movie acquisition.Movie
	var metadataErr, committedProblem error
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
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		var tvSlot *ent.ItemSlot
		var tvSearch *ent.TVSearch
		var seasonArgs workArgs
		var pack *ent.Download
		var seasonJob *rivertype.JobRow
		if call.Operation == "createTVEpisodeSearch" {
			var err error
			tvSlot, err = tvEpisodeSearchSlot(ctx, tx.Catalog, call.SeriesID, call.EpisodeID)
			if err != nil {
				return err
			}
		}
		if call.Operation == "createTVSeasonSearch" {
			var err error
			seasonArgs, err = tvSeasonSearchArgs(ctx, tx.Catalog, call)
			if err != nil {
				return err
			}
			call = scopeTVSeasonReplay(call, seasonArgs)
		}
		if call.Operation == "grabTVRelease" {
			var err error
			tvSearch, err = authorizedTVSearch(ctx, tx.Catalog, tvGrabPermission, call.SearchID)
			if err != nil {
				return err
			}
		}
		if call.Operation == "grabTVSeasonPack" {
			var err error
			seasonJob, err = app.authorizeTVPackGrabJob(ctx, tx, call.JobID)
			if err != nil {
				return err
			}
		}
		if call.Operation == "retryTVImport" {
			if err := authorizeTVImportRetry(ctx, tx.Catalog, call.DownloadID); err != nil {
				return err
			}
		}
		if isDownloadAction(call.Operation) {
			if err := authorizeDownloadAction(ctx, tx.Catalog, call.DownloadID); err != nil {
				return err
			}
		}
		if call.Operation == "retryTVPackReservation" {
			var err error
			pack, err = authorizeTVPackRetry(ctx, tx, call.ReservationID)
			if err != nil {
				return err
			}
		}
		if call.IdempotencyKey != "" {
			prior, err := tx.Catalog.Operation.Get(ctx, call.IdempotencyKey)
			switch {
			case err == nil && time.Since(prior.CreatedAt) < 24*time.Hour:
				if call.RequestHash != prior.RequestHash {
					return problem(422, "idempotency_key_reused", "This idempotency key was used for another request")
				}
				reply = httpapi.Reply{Status: prior.Status, Body: prior.Response, Location: prior.Location, Replayed: true}
				return nil
			case err == nil:
				if err := tx.Catalog.Operation.DeleteOneID(prior.ID).Exec(ctx); err != nil {
					return err
				}
			case !ent.IsNotFound(err):
				return err
			}
		}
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
		if refusal, ok := commitGrabRefusal(err); ok {
			committedProblem = refusal
			return nil
		}
		if err != nil {
			return err
		}
		if call.IdempotencyKey != "" {
			return tx.Catalog.Operation.Create().SetID(call.IdempotencyKey).SetRequestHash(call.RequestHash).
				SetStatus(reply.Status).SetLocation(reply.Location).SetResponse(reply.Body).Exec(ctx)
		}
		return nil
	})
	if err == nil {
		err = committedProblem
	}
	return reply, err
}

func authorizeMovieMonitor(ctx context.Context, catalog *ent.Client) error {
	// The monitored movie imports into the default movie root (IAM-064).
	target := access.Target{Kind: access.KindMovie}
	if root, err := defaultMovieRoot(ctx, catalog); err == nil {
		if target, err = rootTarget(ctx, catalog, root.ID); err != nil {
			return err
		}
	} else if !ent.IsNotFound(err) {
		return err
	}
	return authorizeTarget(ctx, "library:create", target)
}

func (app *App) monitorMovie(ctx context.Context, tx *store.Tx, input acquisition.Movie, searchOnAdd bool, providerErr error) (httpapi.Reply, error) {
	if providerErr != nil {
		return httpapi.Reply{}, providerErr
	}
	if err := authorizeMovieMonitor(ctx, tx.Catalog); err != nil {
		return httpapi.Reply{}, err
	}
	// Adding a monitored movie again is idempotent; another movie is added
	// beside it (multi-movie library).
	monitored, err := store.MonitoredMovies(ctx, tx.Catalog)
	if err != nil {
		return httpapi.Reply{}, err
	}
	if i := slices.IndexFunc(monitored, func(m *store.Movie) bool { return m.MetadataID == input.ID }); i >= 0 {
		prior := monitored[i]
		if prior.RuntimeMinutes == nil && input.RuntimeMinutes != nil {
			if err := store.SetMovieRuntime(ctx, tx, prior.ID, *input.RuntimeMinutes); err != nil {
				return httpapi.Reply{}, err
			}
			if prior, err = store.MovieByID(ctx, tx.Catalog, prior.ID); err != nil {
				return httpapi.Reply{}, err
			}
		}
		return response(201, itemBody(prior, nil))
	}
	if strings.HasPrefix(input.ID, "tmdb:") {
		adoptedIDs := make([]string, 0, len(input.ExternalIDs))
		for _, id := range input.ExternalIDs {
			adoptedIDs = append(adoptedIDs, "library:"+id)
		}
		movies, err := store.AllMovies(ctx, tx.Catalog)
		if err != nil {
			return httpapi.Reply{}, err
		}
		if slices.ContainsFunc(movies, func(m *store.Movie) bool { return slices.Contains(adoptedIDs, m.MetadataID) }) {
			return httpapi.Reply{}, problem(409, "title_exists", "This movie already exists in the library")
		}
	}
	view, err := store.CreateMovie(ctx, tx, store.MovieInput{Title: input.Title, Year: input.Year,
		RuntimeMinutes: input.RuntimeMinutes, Slot: Slot, ExternalIDs: append([]string{input.ID}, input.ExternalIDs...)})
	if errors.Is(err, store.ErrMovieHasNoSlot) {
		return httpapi.Reply{}, problem(409, "conflict", "Configure a default movie root folder and a movie quality profile before monitoring a movie")
	}
	if errors.Is(err, store.ErrMovieExists) {
		return httpapi.Reply{}, problem(409, "title_exists", "This movie already exists in the library")
	}
	if err != nil {
		return httpapi.Reply{}, err
	}
	if err := publishChange(ctx, tx, "items", "item", view.APIID(), "created", 1); err != nil {
		return httpapi.Reply{}, err
	}
	// Search-on-add is opt-in (DOM-073); the search runs in the added lane
	// (DLD-111).
	if searchOnAdd {
		if _, err := app.managed.QueueItemSearch(ctx, tx, view.ID, searchintent.LaneAdded, "added", nil); err != nil {
			return httpapi.Reply{}, err
		}
	}
	return response(201, itemBody(view, nil))
}

func (app *App) createSearch(ctx context.Context, tx *store.Tx, itemID string) (httpapi.Reply, error) {
	id, err := strconv.ParseInt(itemID, 10, 64)
	if err != nil {
		return httpapi.Reply{}, problem(404, "not_found", "Movie not found")
	}
	item, err := store.MovieByID(ctx, tx.Catalog, id)
	if err != nil {
		return httpapi.Reply{}, notFound(err, "Movie not found")
	}
	if err := authorizeMovie(ctx, tx.Catalog, "library:execute:search", item); err != nil {
		return httpapi.Reply{}, err
	}
	if !item.Monitored {
		return httpapi.Reply{}, adoptedReadOnly()
	}
	searchID, err := uuid.NewV7()
	if err != nil {
		return httpapi.Reply{}, err
	}
	if err := tx.Catalog.Search.Create().SetID(searchID.String()).SetItemID(item.ID).Exec(ctx); err != nil {
		return httpapi.Reply{}, err
	}
	requester := httpapi.RequestMetaFrom(ctx).Principal.UserID
	if _, err := app.enqueue(ctx, tx, workArgs{Action: "search", ItemID: item.ID, Target: searchID.String(), Owner: app.server.OwnerName, Requester: requester}, 0); err != nil {
		return httpapi.Reply{}, err
	}
	slots, err := managed.ItemSlotDefinitions(ctx, tx, item.ID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	if err := managed.RecordUserSearch(ctx, tx, item.ID, slots, searchID.String(), requester, app.clock()); err != nil {
		return httpapi.Reply{}, err
	}
	return response(202, map[string]string{"searchId": searchID.String()})
}

func (app *App) grab(ctx context.Context, tx *store.Tx, searchID, resultID string, clientSpace evaluate.Space) (httpapi.Reply, error) {
	search, err := tx.Catalog.Search.Get(ctx, searchID)
	if err != nil {
		return httpapi.Reply{}, notFound(err, "Search not found")
	}
	item, err := store.MovieByID(ctx, tx.Catalog, search.ItemID)
	if err != nil {
		return httpapi.Reply{}, notFound(err, "Movie not found")
	}
	if err := authorizeMovie(ctx, tx.Catalog, "library:execute:grab", item); err != nil {
		return httpapi.Reply{}, err
	}
	if !item.Monitored {
		return httpapi.Reply{}, adoptedReadOnly()
	}
	if time.Since(search.CreatedAt) > time.Hour {
		return httpapi.Reply{}, problem(422, "search_expired", "Start a new search before grabbing a release")
	}
	torrentEnabled, err := torrentConfigured(ctx, tx.Catalog)
	if err != nil {
		return httpapi.Reply{}, err
	}
	releases := search.Releases
	if id := managed.ManagedResultIndexer(resultID); id != "" {
		releases, err = managed.ManagedSearchResults(ctx, tx.Catalog, search.ID, id, torrentEnabled)
		if err != nil {
			return httpapi.Reply{}, err
		}
	} else if search.State != "succeeded" {
		return httpapi.Reply{}, problem(409, "conflict", "Search results are unavailable")
	}
	index := slices.IndexFunc(releases, func(release model.Release) bool { return release.ID == resultID })
	if index < 0 {
		return httpapi.Reply{}, problem(404, "not_found", "Release not found")
	}
	candidate := releases[index]
	if candidate.Protocol == model.ProtocolTorrent && !torrentEnabled {
		return httpapi.Reply{}, errTorrentNotConfigured
	}
	existing, err := tx.Catalog.Download.Query().Where(download.HasTargetsWith(downloadtarget.ItemIDEQ(search.ItemID)), download.ReleaseIDEQ(resultID)).Exist(ctx)
	if err != nil {
		return httpapi.Reply{}, err
	}
	if existing && candidate.Accepted {
		blocked, err := releaseBlocked(ctx, tx.Catalog, candidate, "")
		if err != nil {
			return httpapi.Reply{}, err
		}
		if !blocked {
			return httpapi.Reply{}, problem(409, "conflict", "A Download already tracks this release")
		}
	}
	candidate, err = app.evaluateGrab(ctx, tx, item, candidate, clientSpace, torrentEnabled)
	if err != nil {
		return httpapi.Reply{}, err
	}
	row, job, err := app.startGrab(ctx, tx, search.ItemID, candidate, requestPrincipal(ctx).UserID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	if err := writeReleaseDecision(ctx, tx, item, releasedecision.SourceGrab, "", candidate, &row.ID); err != nil {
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

// startGrab is the one grab path for interactive and automatic grabs: it
// re-checks the blocklist (EVL-058), creates the Download and enqueues its
// submission in the caller's transaction. requester is empty for automatic
// grabs.
func (app *App) startGrab(ctx context.Context, tx *store.Tx, movieID int64, candidate model.Release, requester string) (*ent.Download, *rivertype.JobRow, error) {
	var clientTarget string
	var obligation *model.SeedObligation
	if candidate.Protocol == model.ProtocolTorrent {
		// Client selection (DLD-023) orders the torrent clients.
		clients, err := selectDownloadClients(ctx, tx.Catalog, candidate.Protocol, dlclient.Routing{})
		if err != nil {
			return nil, nil, err
		}
		if len(clients) == 0 {
			return nil, nil, errTorrentNotConfigured
		}
		clientTarget = clients[0].target
		captured := captureSeedObligation(candidate.Seed, clients[0].settings)
		obligation = &captured
	}
	// The blocklist may have grown since the search was evaluated (EVL-058).
	blocked, err := releaseBlocked(ctx, tx.Catalog, candidate, "")
	if err != nil {
		return nil, nil, err
	}
	if blocked {
		return nil, nil, errReleaseBlocked
	}
	projection, err := store.RefreshMovie(ctx, tx, movieID)
	if err != nil {
		return nil, nil, err
	}
	if projection.ItemSlotID == 0 {
		return nil, nil, store.ErrMovieHasNoSlot
	}
	// A Download of the same release for this movie that is still fetching
	// takes the slot as a new target instead of a second grab (EVL-091).
	attached, added, err := tx.AttachDownloadTargets(ctx, candidate.ID, projection.ItemSlotID)
	if err != nil {
		return nil, nil, err
	}
	if attached != nil && len(added) > 0 {
		return app.movieTargetAttached(ctx, tx, attached, requester)
	}
	existing, err := tx.Catalog.Download.Query().Where(download.HasTargetsWith(downloadtarget.ItemIDEQ(movieID)), download.ReleaseIDEQ(candidate.ID)).Exist(ctx)
	if err != nil {
		return nil, nil, err
	}
	if existing {
		return nil, nil, errDownloadExists
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, nil, err
	}
	create := tx.Catalog.Download.Create().SetID(id.String()).SetReleaseID(candidate.ID).
		SetReleaseTitle(candidate.Title).SetNzbURL(candidate.NZBURL)
	if obligation != nil {
		create.SetTorrentTarget(clientTarget).SetSeedObligation(obligation)
	}
	row, err := create.Save(ctx)
	if err != nil {
		return nil, nil, err
	}
	// The grab's one target is the movie in its slot (D20, DLD-008),
	// committed with the ItemSlot's version bump (EVL-093).
	if err := tx.LockItemSlots(ctx, projection.ItemSlotID); err != nil {
		return nil, nil, err
	}
	if _, err := tx.AddDownloadTargets(ctx, row.ID, projection.ItemSlotID); err != nil {
		return nil, nil, err
	}
	if err := publishChange(ctx, tx, "activity", "download", row.ID, "created", row.Version); err != nil {
		return nil, nil, err
	}
	if err := downloads.PublishDownload(ctx, tx, contract.Grabbed, row, requester, "", Slot, nil, ""); err != nil {
		return nil, nil, err
	}
	job, err := app.enqueue(ctx, tx, workArgs{Action: "submit", ItemID: movieID, Target: row.ID, Owner: app.server.OwnerName, Requester: requester, TorrentTarget: clientTarget}, 0)
	if err != nil {
		return nil, nil, err
	}
	return row, job, nil
}

// movieTargetAttached publishes and announces a target attached to an
// existing Download (EVL-091, TargetAttached) and returns that Download's
// submit job; no new submission is enqueued. A Download whose submit job is
// no longer listed is reported as already tracked.
func (app *App) movieTargetAttached(ctx context.Context, tx *store.Tx, row *ent.Download, requester string) (*ent.Download, *rivertype.JobRow, error) {
	if err := publishChange(ctx, tx, "activity", "download", row.ID, "target_attached", row.Version); err != nil {
		return nil, nil, err
	}
	if err := downloads.PublishDownload(ctx, tx, contract.Grabbed, row, requester, "", Slot, nil, ""); err != nil {
		return nil, nil, err
	}
	jobs, err := app.store.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds((workArgs{}).Kind()).First(1).Where(
		`args ->> 'action' = @action AND args ->> 'target' = @target`,
		river.NamedArgs{"action": "submit", "target": row.ID}))
	if err != nil {
		return nil, nil, err
	}
	if len(jobs.Jobs) == 0 {
		return nil, nil, errDownloadExists
	}
	return row, jobs.Jobs[0], nil
}

func (app *App) reindex(ctx context.Context, tx *store.Tx) (httpapi.Reply, error) {
	movie, err := store.MonitoredMovie(ctx, tx.Catalog)
	if err != nil {
		return httpapi.Reply{}, notFound(err, "Monitor the movie before reindexing")
	}
	if err := authorizeMovie(ctx, tx.Catalog, "library:execute:import", movie); err != nil {
		return httpapi.Reply{}, err
	}
	job, err := app.enqueue(ctx, tx, workArgs{Action: "reindex", ItemID: movie.ID, Target: movie.APIID(), Owner: app.server.OwnerName}, 0)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return acceptedJob(job)
}

type dedupePolicy int

const (
	whilePending dedupePolicy = iota + 1
	whilePendingOrRunning
)

// The first-live River kind dispatches several logical job kinds by action.
var workDedupePolicies = map[string]dedupePolicy{
	"search":              whilePendingOrRunning,
	tvSearchAction:        whilePendingOrRunning,
	tvSeasonSearchAction:  whilePendingOrRunning,
	tvSubmitAction:        whilePending,
	tvObserveAction:       whilePending,
	tvImportAction:        whilePendingOrRunning,
	"submit":              whilePending,
	"observe":             whilePending,
	"import":              whilePendingOrRunning,
	"reindex":             whilePendingOrRunning,
	"seed":                whilePending,
	releaseSourceAction:   whilePending,
	tvReleaseSourceAction: whilePending,
	writeMetadataAction:   whilePending,
	clientCleanupAction:   whilePending,
	retireCleanAction:     whilePending,
	tvWriteMetadataAction: whilePending,
	// Extraction and the processing hold (05-downloads §10, §11).
	extractAction:           whilePending,
	processingResumeAction:  whilePending,
	processingTimeoutAction: whilePending,
}

// tvQueue runs TV episode acquisition actions. The River kind stays first_live, so an older
// node still recognizes the jobs when it rescues or lists them, but it does
// not work this queue and so never claims an action it cannot run.
const tvQueue = "tv"

func workQueue(args workArgs) string {
	// Library file work runs in the io queue (IMP-093).
	if libraryActions[args.Action] {
		return ioQueue
	}
	// A client_cleanup job of a TV download carries no item.
	if args.Action == clientCleanupAction && args.ItemID == 0 {
		return tvQueue
	}
	switch args.Action {
	case tvSearchAction, tvSubmitAction, tvObserveAction:
		return tvQueue
	case tvSeasonSearchAction:
		return tvSeasonSearchQueue
	case extractAction, processingResumeAction, processingTimeoutAction:
		return extractQueue
	default:
		return river.QueueDefault
	}
}

func (app *App) enqueue(ctx context.Context, tx *store.Tx, args workArgs, delay time.Duration) (*rivertype.JobRow, error) {
	policy, ok := workDedupePolicies[args.Action]
	if !ok {
		return nil, fmt.Errorf("no dedupe policy for job action %q", args.Action)
	}
	pending := []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	}
	active := append(pending, rivertype.JobStateRunning)
	states := active
	if policy == whilePending {
		states = pending
	}
	// The immediate write transaction serializes this lookup with both
	// River claims and other enqueues. It also finds jobs inserted by older
	// binaries that did not set a River uniqueness key.
	var movie any = args.ItemID
	if tx.IsPostgres() {
		movie = strconv.FormatInt(args.ItemID, 10) // PostgreSQL's JSON ->> returns text.
	}
	match := river.NewJobListParams().Kinds(args.Kind()).First(1).Where(
		`args ->> 'action' = @action AND args ->> 'itemId' = @movie AND args ->> 'target' = @target AND args ->> 'owner' = @owner`,
		river.NamedArgs{"action": args.Action, "movie": movie, "target": args.Target, "owner": args.Owner},
	)
	if args.Action == tvSeasonSearchAction {
		match = match.Where(`args ->> 'requester' = @requester AND args ->> 'tvSeasonPlacement' = @placement AND args ->> 'tvSeasonRoot' = @root`,
			river.NamedArgs{"requester": args.Requester, "placement": args.TVSeasonPlacement, "root": args.TVSeasonRoot})
	}
	existing, err := app.store.Queue.JobListTx(ctx, tx.SQL, match.States(states...))
	if err != nil {
		return nil, err
	}
	if len(existing.Jobs) != 0 {
		return existing.Jobs[0], nil
	}
	args.AfterJobID = 0
	if policy == whilePending {
		// River requires Running in UniqueOpts.ByState. Include a running
		// predecessor's ID so its successor gets a different uniqueness key.
		running, err := app.store.Queue.JobListTx(ctx, tx.SQL, match.States(rivertype.JobStateRunning))
		if err != nil {
			return nil, err
		}
		if len(running.Jobs) != 0 {
			args.AfterJobID = running.Jobs[0].ID
		}
	}
	opts := &river.InsertOpts{
		Queue:       workQueue(args),
		MaxAttempts: 12,
		UniqueOpts:  river.UniqueOpts{ByArgs: true, ByState: active},
	}
	if delay > 0 {
		opts.ScheduledAt = time.Now().UTC().Add(delay)
	}
	result, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, opts)
	if err != nil {
		return nil, err
	}
	if result.UniqueSkippedAsDuplicate {
		return result.Job, nil
	}
	if err := tx.Publish(ctx, "jobs", "job", map[string]any{"type": "job", "id": strconv.FormatInt(result.Job.ID, 10), "state": "queued"}); err != nil {
		return nil, err
	}
	return result.Job, nil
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
	return tx.Publish(ctx, topic, "resource.changed", map[string]any{
		"type": "resource.changed", "resource": kind, "id": id, "action": action, "version": version,
	})
}

func appJobState(state rivertype.JobState) string {
	switch state {
	case rivertype.JobStateRunning:
		return "running"
	case rivertype.JobStateCompleted:
		return "succeeded"
	case rivertype.JobStateDiscarded:
		return "failed"
	case rivertype.JobStateCancelled:
		return "cancelled"
	default:
		return "queued"
	}
}

func jobBody(job *rivertype.JobRow) map[string]any {
	var args workArgs
	_ = json.Unmarshal(job.EncodedArgs, &args)
	kind := "download"
	switch args.Action {
	case clientCleanupAction, retireCleanAction:
		// A TV cleanup job carries no item.
		if args.ItemID == 0 {
			kind = "tv_download"
		}
	case "search":
		kind = "search"
	case tvSearchAction:
		kind = "tv_search"
	case tvSeasonSearchAction:
		kind = "tv_season"
	case tvSubmitAction, tvObserveAction, tvImportAction, tvReleaseSourceAction, tvWriteMetadataAction:
		kind = "tv_download"
	case "reindex":
		kind = "item"
	}
	return map[string]any{
		"id": strconv.FormatInt(job.ID, 10), "type": args.Action, "state": appJobState(job.State),
		"createdAt": job.CreatedAt.UTC(), "startedAt": job.AttemptedAt, "finishedAt": job.FinalizedAt, "createdBy": args.Owner,
		"target": map[string]string{"type": kind, "id": args.Target}, "progress": map[string]any{},
	}
}

func (app *App) getJob(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	id, err := strconv.ParseInt(call.JobID, 10, 64)
	if err != nil || id <= 0 {
		return httpapi.Reply{}, problem(404, "not_found", "Job not found")
	}
	job, err := app.store.Queue.JobGet(ctx, id)
	if errors.Is(err, rivertype.ErrNotFound) || err == nil && (job.Kind == (tvPackArgs{}).Kind() || job.Kind == (tvPackImportArgs{}).Kind()) {
		return httpapi.Reply{}, problem(404, "not_found", "Job not found")
	}
	if err != nil {
		return httpapi.Reply{}, err
	}
	if job.Kind == (requestpolicy.FulfilArgs{}).Kind() {
		return app.getRequestJob(ctx, job)
	}
	var args workArgs
	if job.Kind == (workArgs{}).Kind() && json.Unmarshal(job.EncodedArgs, &args) == nil {
		if (args.Action == clientCleanupAction || args.Action == retireCleanAction) && args.ItemID == 0 {
			if err := authorizeTVDownloadJob(ctx, app.store.Catalog, args); err != nil {
				return httpapi.Reply{}, err
			}
		}
		switch args.Action {
		case tvSearchAction:
			if _, err := authorizedTVSearch(ctx, app.store.Catalog, tvSearchPermission, args.Target); err != nil {
				return httpapi.Reply{}, err
			}
		case tvSeasonSearchAction:
			if err := authorizeTVSeasonSearchJob(ctx, app.store.Catalog, args); err != nil {
				return httpapi.Reply{}, err
			}
		case tvSubmitAction, tvObserveAction, tvImportAction, tvReleaseSourceAction, tvWriteMetadataAction:
			if err := authorizeTVDownloadJob(ctx, app.store.Catalog, args); err != nil {
				return httpapi.Reply{}, err
			}
		}
	}
	return response(200, jobBody(job))
}

// listItems lists the movies in the caller's library:read scope; the
// cursor pages that filtered list (IAM-060).
func (app *App) listItems(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	filter, none, err := movieScopeFilter(ctx, app.store.Catalog, access.ScopeFilter(requestPrincipal(ctx), "library:read"))
	if err != nil {
		return httpapi.Reply{}, err
	}
	var preds []predicate.Item
	if filter != nil {
		preds = append(preds, filter)
	}
	var movies []*store.Movie
	if !none {
		movies, err = store.Movies(ctx, app.store.Catalog, preds...)
	}
	if err != nil {
		return httpapi.Reply{}, err
	}
	bodies := make([]map[string]any, 0, len(movies))
	for _, movie := range movies {
		files, err := store.MovieFilesOf(ctx, app.store.Catalog, movie.ID)
		if err != nil {
			return httpapi.Reply{}, err
		}
		body, err := catalogItemBody(ctx, app.store.Catalog, movie, files)
		if err != nil {
			return httpapi.Reply{}, err
		}
		bodies = append(bodies, body)
	}
	return page(call, "items", bodies)
}

func itemBody(movie *store.Movie, files []store.MovieFile) map[string]any {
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

// listDownloads lists downloads when movies are in the caller's
// activity:read scope; activity is scoped by media kind only (IAM-062).
func (app *App) listDownloads(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	var rows []*ent.Download
	var err error
	if all, _ := access.ScopeFilter(requestPrincipal(ctx), "activity:read").LibraryGroups(access.KindMovie); all {
		// TV episode downloads are listed by listTVDownloads.
		rows, err = app.store.Catalog.Download.Query().Where(store.NotTVDownload()).WithTargets().Order(ent.Asc("id")).All(ctx)
	}
	if err != nil {
		return httpapi.Reply{}, err
	}
	policies, simulate, err := loadDownloadPolicies(ctx, app.store.Catalog)
	if err != nil {
		return httpapi.Reply{}, err
	}
	reasons, err := loadImportReasonPolicy(ctx, app.store.Catalog)
	if err != nil {
		return httpapi.Reply{}, err
	}
	bodies := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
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
		if torrent := torrentBody(row, policies); torrent != nil {
			body["torrent"] = torrent
		}
		// Running policy clocks with their thresholds (DLD-061).
		subject := nzbfastPolicySubject("movie")
		if row.TorrentTarget != "" {
			subject = policySubject{caps: dlclient.Caps{Protocol: dlclient.Torrent, Progress: true, SwarmCounts: true}, clientID: policyClientTorrent, mediaKind: "movie"}
		}
		if clocks := runningPolicyClocks(row, policies, reasons, simulate, subject); len(clocks) > 0 {
			body["policyClocks"] = clocks
		}
		bodies = append(bodies, body)
	}
	return page(call, "downloads", bodies)
}

func (app *App) searchResults(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	if call.IndexerID != "" && call.IndexerID != IndexerID {
		exists, err := app.store.Catalog.Indexer.Query().Where(indexer.IDEQ(call.IndexerID)).Exist(ctx)
		if err != nil {
			return httpapi.Reply{}, err
		}
		if !exists {
			return httpapi.Reply{}, problem(404, "not_found", "Indexer not found")
		}
	}
	search, err := app.store.Catalog.Search.Get(ctx, call.SearchID)
	if err != nil {
		return httpapi.Reply{}, notFound(err, "Search not found")
	}
	item, err := store.MovieByID(ctx, app.store.Catalog, search.ItemID)
	if err != nil {
		return httpapi.Reply{}, notFound(err, "Search not found")
	}
	if err := authorizeMovie(ctx, app.store.Catalog, "library:execute:search", item); err != nil {
		return httpapi.Reply{}, err
	}
	if time.Since(search.CreatedAt) > time.Hour {
		return httpapi.Reply{}, problem(422, "search_expired", "Search results have expired")
	}
	var releases []model.Release
	if call.IndexerID != IndexerID {
		enabled, err := torrentConfigured(ctx, app.store.Catalog)
		if err != nil {
			return httpapi.Reply{}, err
		}
		releases, err = managed.ManagedSearchResults(ctx, app.store.Catalog, call.SearchID, call.IndexerID, enabled)
		if err != nil {
			return httpapi.Reply{}, err
		}
	}
	if call.IndexerID == "" || call.IndexerID == IndexerID {
		releases = append(releases, search.Releases...)
	}
	return page(call, "search:"+call.SearchID+":"+call.IndexerID, searchResultBodies(releases, Slot))
}

func searchResultBodies(releases []model.Release, slot string) []map[string]any {
	// Accepted releases are ranked together across indexers by their stored
	// rank keys (EVL-081); rejected releases follow (EVL-100).
	ranked := rankReleases(releases)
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
			body["evaluation"] = evaluationBody(release)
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
