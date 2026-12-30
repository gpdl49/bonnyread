package api

import (
	"context"
	"strings"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

type MediaCommands struct {
	movie                   *MovieAPI
	tv                      *TVAPI
	auditTransact           identity.AuditTransaction
	downloadSpace           func(context.Context) evaluate.Space
	withTorrentSpace        func(context.Context) context.Context
	isDownloadAction        func(string) bool
	authorizeDownloadAction func(context.Context, *ent.Client, string) error
	downloadAction          func(context.Context, *store.Tx, *identity.AuditSink, Call) (Reply, error)
}

func NewMediaCommands(movie *MovieAPI, tv *TVAPI, transact identity.AuditTransaction,
	downloadSpace func(context.Context) evaluate.Space, withTorrentSpace func(context.Context) context.Context,
	isDownloadAction func(string) bool, authorizeDownloadAction func(context.Context, *ent.Client, string) error,
	downloadAction func(context.Context, *store.Tx, *identity.AuditSink, Call) (Reply, error),
) *MediaCommands {
	return &MediaCommands{movie: movie, tv: tv, auditTransact: transact, downloadSpace: downloadSpace,
		withTorrentSpace: withTorrentSpace, isDownloadAction: isDownloadAction, authorizeDownloadAction: authorizeDownloadAction,
		downloadAction: downloadAction}
}

func (api *MediaCommands) Mutate(ctx context.Context, call Call) (Reply, error) {
	var movie acquisition.Movie
	var metadataErr error
	var clientSpace evaluate.Space
	if call.Operation == "grabRelease" {
		clientSpace = api.downloadSpace(ctx)
		ctx = api.withTorrentSpace(ctx)
	}
	if call.Operation == "monitorMovie" {
		if strings.HasPrefix(call.MetadataID, "tmdb:") {
			if err := api.movie.AuthorizeMonitor(ctx); err != nil {
				return Reply{}, err
			}
		}
		movie, metadataErr = api.movie.Lookup(ctx, call.MetadataID)
	}
	reply, err := workflow.RunCommand(ctx, api.auditTransact, func(ctx context.Context, tx *store.Tx) (workflow.Command, error) {
		var tvSlot *ent.ItemSlot
		var tvSearch *ent.TVSearch
		var seasonArgs workflow.Args
		var pack *ent.Download
		var seasonJob *rivertype.JobRow
		if call.Operation == "createTVEpisodeSearch" {
			var err error
			tvSlot, err = api.tv.EpisodeSearchSlot(ctx, tx.Catalog, call.SeriesID, call.EpisodeID)
			if err != nil {
				return workflow.Command{}, err
			}
		}
		if call.Operation == "createTVSeasonSearch" {
			var err error
			seasonArgs, err = api.tv.SeasonSearchArgs(ctx, tx.Catalog, call.SeriesID, call.SeasonID, RequestPrincipal(ctx).UserID)
			if err != nil {
				return workflow.Command{}, err
			}
			call = api.tv.ScopeSeasonReplay(call, seasonArgs)
		}
		if call.Operation == "grabTVRelease" {
			var err error
			tvSearch, err = api.tv.AuthorizeGrab(ctx, tx.Catalog, call.SearchID)
			if err != nil {
				return workflow.Command{}, err
			}
		}
		if call.Operation == "grabTVSeasonPack" {
			var err error
			seasonJob, err = api.tv.AuthorizePackGrabJob(ctx, tx, call.JobID)
			if err != nil {
				return workflow.Command{}, err
			}
		}
		if call.Operation == "retryMovieImport" {
			if err := api.movie.AuthorizeImportRetry(ctx, tx.Catalog, call.DownloadID); err != nil {
				return workflow.Command{}, err
			}
		}
		if call.Operation == "retryTVImport" {
			if err := api.tv.AuthorizeImportRetry(ctx, tx.Catalog, call.DownloadID); err != nil {
				return workflow.Command{}, err
			}
		}
		if api.isDownloadAction(call.Operation) {
			if err := api.authorizeDownloadAction(ctx, tx.Catalog, call.DownloadID); err != nil {
				return workflow.Command{}, err
			}
		}
		if call.Operation == "retryTVPackReservation" {
			var err error
			pack, err = api.tv.AuthorizePackRetry(ctx, tx, call.ReservationID)
			if err != nil {
				return workflow.Command{}, err
			}
		}
		return workflow.Command{
			IdempotencyKey: call.IdempotencyKey,
			RequestHash:    call.RequestHash,
			Apply: func(ctx context.Context, tx *store.Tx, audit *identity.AuditSink) (workflow.Reply, error) {
				var reply Reply
				var err error
				switch call.Operation {
				case "monitorMovie":
					reply, err = api.movie.Monitor(ctx, tx, movie, call.SearchOnAdd, metadataErr, call.MinimumAvailability)
				case "setMovieAvailability":
					err = api.movie.search().SetAvailability(ctx, tx, RequestPrincipal(ctx), call.ItemID, call.SlotID,
						titleslot.MinimumAvailability(call.MinimumAvailability))
					reply = Reply{Status: 204, Body: []byte("null")}
				case "createSearch":
					reply, err = api.movie.CreateSearch(ctx, tx, call.ItemID)
				case "createTVEpisodeSearch":
					reply, err = api.tv.CreateEpisodeSearch(ctx, tx, tvSlot)
				case "createTVSeasonSearch":
					reply, err = api.tv.CreateSeasonSearch(ctx, tx, seasonArgs)
				case "grabRelease":
					reply, err = api.movie.Grab(ctx, tx, call.SearchID, call.ResultID, clientSpace)
				case "grabTVRelease":
					reply, err = api.tv.GrabRelease(ctx, tx, tvSearch, call.ResultID)
				case "grabTVSeasonPack":
					reply, err = api.tv.GrabSeasonPack(ctx, tx, seasonJob, call.ResultID)
				case "retryMovieImport":
					reply, err = api.movie.RetryImport(ctx, tx, audit, call.DownloadID, call.Version)
				case "retryTVImport":
					reply, err = api.tv.RetryImport(ctx, tx, audit, call.DownloadID, call.Version)
				case "retryTVPackReservation":
					reply, err = api.tv.RetryPackReservation(ctx, tx, audit, pack, call.Version)
				case "reindexLibrary":
					reply, err = api.movie.Reindex(ctx, tx)
				case "failDownload", "removeDownload", "ignoreDownload":
					reply, err = api.downloadAction(ctx, tx, audit, call)
				}
				return workflow.Reply(reply), err
			},
		}, nil
	})
	if err == workflow.ErrIdempotencyKeyReused {
		err = &Problem{Status: 422, Code: workflow.ErrIdempotencyKeyReused.Error(), Detail: "This idempotency key was used for another request"}
	}
	switch call.Operation {
	case "createSearch", "grabRelease", "reindexLibrary", "setMovieAvailability":
		err = api.movie.problem(err)
	}
	return Reply(reply), err
}
