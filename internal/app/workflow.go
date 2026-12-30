package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const observationDelay = 2 * time.Second

var errUnsafeImportName = errors.New("movie naming produced no usable library path")

type worker struct {
	river.WorkerDefaults[workArgs]
	app *App
}

// Timeout extends only the TV actions that can read a whole episode. Zero
// keeps the client's job timeout. River also waits this long before it rescues
// a running job whose process died.
func (*worker) Timeout(job *river.Job[workArgs]) time.Duration {
	switch job.Args.Action {
	case tvSubmitAction, tvObserveAction, tvImportAction:
		return tvFileTimeout
	case downloads.ExtractAction, downloads.ProcessingResumeAction, downloads.ProcessingTimeoutAction:
		return downloads.ExtractTimeout
	default:
		return 0
	}
}

// workflowTimeout lets the jobs health check judge a workflow job by the
// deadline its worker gives it. Other kinds keep the default.
func workflowTimeout(kind string, encoded []byte) time.Duration {
	if kind == (tvPackImportArgs{}).Kind() {
		return tvFileTimeout
	}
	var job river.Job[workArgs]
	if kind != job.Args.Kind() || json.Unmarshal(encoded, &job.Args) != nil {
		return 0
	}
	return (*worker)(nil).Timeout(&job)
}

type attempt struct {
	app   *App
	job   *river.Job[workArgs]
	fence store.Fence
	// keys holds a library action's concurrency keys (IMP-093, IMP-094).
	keys *jobkey.Ring
}

func (worker *worker) Work(ctx context.Context, job *river.Job[workArgs]) error {
	work := attempt{app: worker.app, job: job}
	// The title key comes first: a job that waits for it snoozes without
	// taking its subject's fence from a running job.
	ctx, err := work.holdLibraryKey(ctx)
	if err != nil {
		return err
	}
	defer work.releaseKeys(ctx)
	// Library actions run in the io queue beside the default and tv queues'
	// jobs on the same subject (IMP-093). A job waits for a running holder
	// instead of taking its fence, which would fail the holder after its
	// external effects and repeat them on retry.
	work.fence, err = worker.app.store.ClaimIdle(ctx, workSubject(job.Args), job.JobRow)
	if errors.Is(err, store.ErrSubjectBusy) {
		return keyBusySnooze()
	}
	if err != nil {
		return err
	}
	return work.run(ctx)
}

// workSubject names the durable fence that serializes a job with every other
// job about the same movie, TV search or TV download.
func workSubject(args workArgs) string {
	switch args.Action {
	case tvSearchAction:
		return "tv_search:" + args.Target
	case tvSeasonSearchAction:
		return "tv_season_search:" + args.Requester + ":" + args.TVSeasonPlacement + ":" + args.Target + ":" + args.TVSeasonRoot
	case tvSubmitAction, tvObserveAction, tvImportAction, tvReleaseSourceAction, tvWriteMetadataAction:
		return tvDownloadSubject(args.Target)
	case downloads.ExtractAction, downloads.ProcessingResumeAction, downloads.ProcessingTimeoutAction, downloads.ClientCleanupAction, retireCleanAction:
		if args.ItemID == 0 {
			return tvDownloadSubject(args.Target)
		}
		return "movie:" + strconv.FormatInt(args.ItemID, 10)
	default:
		return "movie:" + strconv.FormatInt(args.ItemID, 10)
	}
}

func (work attempt) run(ctx context.Context) error {
	switch work.job.Args.Action {
	case "search":
		return work.search(ctx)
	case tvSearchAction:
		return work.searchTVEpisode(ctx)
	case tvSeasonSearchAction:
		return work.searchTVSeason(ctx)
	case tvSubmitAction, tvObserveAction:
		return work.downloadTV(ctx)
	case tvImportAction:
		return work.importTV(ctx)
	case "submit", "observe":
		return work.download(ctx)
	case "import":
		return work.importFile(ctx)
	case "seed":
		return work.seed(ctx)
	case "reindex":
		return work.reindex(ctx)
	case releaseSourceAction:
		return work.releaseMovieSource(ctx)
	case tvReleaseSourceAction:
		return work.releaseTVSource(ctx)
	case downloads.ClientCleanupAction:
		return work.cleanupClient(ctx)
	case retireCleanAction:
		return work.cleanRetired(ctx)
	case writeMetadataAction, tvWriteMetadataAction:
		return work.writeMetadata(ctx)
	case downloads.ExtractAction:
		return work.extractPayload(ctx)
	case downloads.ProcessingResumeAction, downloads.ProcessingTimeoutAction:
		return work.processingStep(ctx)
	default:
		return river.JobCancel(errors.New("unknown Bonnyread job"))
	}
}

func (work attempt) complete(ctx context.Context, fn func(*store.Tx) error) error {
	return store.Complete(ctx, work.app.store, work.fence, work.job, func(tx *store.Tx) error {
		if err := work.checkKeys(ctx, tx); err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			return err
		}
		return tx.Publish(ctx, "jobs", "job", map[string]any{
			"type": "job", "id": strconv.FormatInt(work.job.ID, 10), "state": "succeeded",
		})
	})
}

func (work attempt) search(ctx context.Context) error {
	movie, err := store.MovieByID(ctx, work.app.store.Catalog, work.job.Args.ItemID)
	if err != nil {
		return err
	}
	if !movie.Monitored {
		return river.JobCancel(adoptedReadOnly())
	}
	indexers, err := work.app.store.Catalog.Indexer.Query().WithState().Order(ent.Asc(indexer.FieldPriority, indexer.FieldID)).All(ctx)
	if err != nil {
		return err
	}
	if len(indexers) > 0 || work.job.Args.Automatic {
		return work.searchManaged(ctx, movie, indexers)
	}
	found, err := work.app.managed.LegacyIndexer().Search(ctx, acquisition.Movie{ID: movie.MetadataID, Title: movie.Title, Year: movie.Year})
	if err != nil {
		return err
	}
	eval, err := loadMovieEvaluation(ctx, work.app.releaseParser, work.app.store.Catalog, movie, evaluate.Interactive)
	if err != nil {
		return err
	}
	if err := eval.loadSpace(ctx, work.app.store.Catalog, work.app.downloadSpace(ctx)); err != nil {
		return err
	}
	releases := make([]model.Release, 0, len(found))
	for _, release := range found {
		releases = append(releases, eval.searchVerdict(ctx, release.GUID, IndexerID, release))
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		if err := tx.Catalog.Search.UpdateOneID(work.job.Args.Target).SetState("succeeded").SetReleases(releases).Exec(ctx); err != nil {
			return err
		}
		if err := writeReleaseDecisions(ctx, tx, movie, releasedecision.SourceSearch, IndexerID, releases); err != nil {
			return err
		}
		if err := managed.SearchCompleted(ctx, tx, work.job.Args.Target, "searched"); err != nil {
			return err
		}
		return tx.Publish(ctx, "searches", "search.indexer_completed", map[string]any{
			"type": "search.indexer_completed", "searchId": work.job.Args.Target, "indexerId": IndexerID, "outcome": "success", "count": len(releases),
			"_userId": work.job.Args.Requester,
		})
	})
}

func (work attempt) download(ctx context.Context) error {
	row, err := work.app.store.Catalog.Download.Get(ctx, work.job.Args.Target)
	if err != nil {
		return err
	}
	if downloadrow.DownloadTerminal(row.Phase) || row.Phase == download.PhaseImporting ||
		row.Phase == download.PhaseExtracting || row.Phase == download.PhaseProcessing {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	if row.TorrentTarget != "" || work.job.Args.TorrentTarget != "" {
		row, err = work.restoreTorrentTarget(ctx, row)
		if err != nil {
			return err
		}
		if work.job.Args.TorrentTarget != "" && work.job.Args.TorrentTarget != row.TorrentTarget {
			return work.blockClientSubmission(ctx, row)
		}
		// Jobs without a captured target use the one stored with the grab.
		work.job.Args.TorrentTarget = row.TorrentTarget
		return work.torrentDownload(ctx, row)
	}
	if (row.UsenetTarget != "" && row.UsenetTarget != work.app.nzbfastTarget) ||
		(work.job.Args.UsenetTarget != "" && row.UsenetTarget != work.job.Args.UsenetTarget) {
		return work.blockClientSubmission(ctx, row)
	}
	if row.AddIntent {
		return work.observe(ctx, row, work.app.downloader)
	}
	return work.submit(ctx, row)
}

func (work attempt) submit(ctx context.Context, row *ent.Download) error {
	client := work.app.downloader
	if err := client.Verify(ctx, work.app.downloadDir); err != nil {
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "submitting", Detail: "downloader_settings_unverified"}, nil, "submit", observationDelay)
	}
	found, err := client.Observe(ctx, row.ID, "")
	if err != nil {
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "submitting", Detail: "client_observation_unavailable"}, nil, "submit", observationDelay)
	}
	if found.Phase != "submission_unknown" || found.Detail != "marker_absent" {
		row, err = work.consumeIntent(ctx, row)
		if err != nil {
			return err
		}
		return work.recordObservation(ctx, row, found)
	}
	nzb, err := work.app.managed.FetchIndexerNZB(ctx, row)
	if errors.Is(err, managed.ErrTorrentClientUnavailable) {
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "failed", Detail: "protocol_unsupported"}, nil, "", 0)
	}
	if err != nil {
		delay := observationDelay
		var upstream *acquisition.RequestError
		if errors.As(err, &upstream) {
			if upstream.Class == "auth" || upstream.Class == "definition" {
				return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "failed", Detail: "nzb_fetch_unavailable"}, nil, "", 0)
			}
			delay = max(delay, time.Until(upstream.RetryAt))
		}
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "submitting", Detail: "nzb_fetch_unavailable"}, nil, "submit", delay)
	}
	reason, err := work.contentCheck(ctx, row, "movie", downloads.NZBFiles(nzb), dlclient.NZBFastAdapter{}.Caps())
	if err != nil {
		return err
	}
	if reason != "" {
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "failed", Detail: reason}, nil, "", 0)
	}
	return work.sendDownload(ctx, row, client, nzb)
}

func (work attempt) sendDownload(ctx context.Context, row *ent.Download, client downloader, payload []byte) error {
	if row.TorrentTarget != "" {
		if err := downloads.VerifyTorrentTarget(ctx, work.app.store.Catalog, row.TorrentTarget); errors.Is(err, downloads.ErrClientTargetChanged) {
			return work.blockClientSubmission(ctx, row)
		} else if err != nil {
			return err
		}
	}
	row, err := work.consumeIntent(ctx, row)
	if err != nil {
		return err
	}
	if row.TorrentTarget != "" {
		if err := downloads.VerifyTorrentTarget(ctx, work.app.store.Catalog, row.TorrentTarget); errors.Is(err, downloads.ErrClientTargetChanged) {
			return work.deferClientSubmission(ctx, row, true)
		} else if err != nil {
			return err
		}
	}
	receipt, err := client.Add(ctx, row.ID, payload)
	switch {
	case errors.Is(err, nzbfast.ErrRejected):
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "failed", Detail: "add_rejected"}, nil, "", 0)
	case err != nil:
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "submission_unknown", Detail: "add_response_unknown"}, nil, "observe", 0)
	case receipt.Held:
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "duplicate_held", Detail: "duplicate_acknowledged", HeldID: receipt.ClientID}, nil, "observe", 0)
	default:
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "downloading", Detail: "add_acknowledged", ClientID: receipt.ClientID}, nil, "observe", 0)
	}
}

// consumeIntent is committed before the network request. Once it returns a
// successful claim, no future attempt can send another add for this Download.
func (work attempt) consumeIntent(ctx context.Context, row *ent.Download) (*ent.Download, error) {
	var updated *ent.Download
	err := work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		var err error
		updated, err = downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase, func(update *ent.DownloadUpdateOne) {
			update.Where(download.AddIntentEQ(false)).SetAddIntent(true).SetDetail("add_intent_persisted")
			if row.TorrentTarget == "" && row.UsenetTarget == "" && work.app.nzbfastTarget != "" {
				update.SetUsenetTarget(work.app.nzbfastTarget)
			}
		})
		if err != nil {
			return err
		}
		return publishChange(ctx, tx, "activity", "download", row.ID, "updated", updated.Version)
	})
	return updated, err
}

func (work attempt) observe(ctx context.Context, row *ent.Download, client downloader) error {
	known := row.ClientID
	if known == "" {
		known = row.HeldClientID
	}
	polled := time.Now()
	observation, err := client.Observe(ctx, row.ID, known)
	series.DownloadClientPolled("nzbfast", time.Since(polled), err)
	if err != nil {
		phase := string(row.Phase)
		if row.Phase == "submitting" {
			phase = "submission_unknown"
		}
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: phase, Detail: "client_observation_unavailable"}, nil, "observe", observationDelay)
	}
	row, err = work.rememberObservedUsenetTarget(ctx, row, observation)
	if err != nil {
		return err
	}
	if row.Phase == download.PhaseDownloading || row.Phase == download.PhaseImportBlocked {
		updated, failure, err := work.applyDownloadPolicy(ctx, row, downloads.NZBFastPolicySubject("movie"), nil)
		if err != nil {
			return err
		}
		row = updated
		if failure != nil && observation.Phase == string(row.Phase) {
			observation.Phase, observation.Detail = "failed", failure.Detail()
		}
	}
	return work.recordObservation(ctx, row, observation)
}

func (work attempt) recordObservation(ctx context.Context, row *ent.Download, observation nzbfast.Observation) error {
	switch observation.Phase {
	case "failed":
		return work.recordAndFollow(ctx, row, observation, nil, "", 0)
	case "importing":
		// Extraction and the processing hold come first (DLD-068, DLD-076).
		if handled, err := work.settleCompletion(ctx, row, observation.Storage); handled {
			return err
		}
		if row.LibraryPath != "" {
			return work.recordAndFollow(ctx, row, observation, nil, "import", 0)
		}
		effect, err := work.inspectDownloadImport(ctx, row.ID, observation.Storage)
		if err != nil {
			observation.Phase, observation.Detail = "import_blocked", "unsafe_or_missing_payload"
			return work.recordAndFollow(ctx, row, observation, nil, "observe", observationDelay)
		}
		return work.recordAndFollow(ctx, row, observation, &effect, "import", 0)
	default:
		return work.recordAndFollow(ctx, row, observation, nil, "observe", observationDelay)
	}
}

func (work attempt) recordAndFollow(ctx context.Context, row *ent.Download, observation nzbfast.Observation, effect *placement.Effect, next string, delay time.Duration) error {
	return work.complete(ctx, func(tx *store.Tx) error {
		if effect != nil {
			movieID, err := downloadrow.DownloadItemID(ctx, tx.Catalog, row.ID)
			if err != nil {
				return err
			}
			movie, err := store.MovieByID(ctx, tx.Catalog, movieID)
			if err != nil {
				return err
			}
			planned, err := work.planImport(ctx, tx, movie, row.ReleaseTitle, *effect)
			switch {
			case errors.Is(err, errUnsafeImportName):
				observation.Phase, observation.Detail = "import_blocked", "unsafe_or_missing_payload"
				effect, next, delay = nil, "observe", observationDelay
			case err != nil:
				return err
			default:
				effect = &planned
			}
		}
		clientID, heldID := row.ClientID, row.HeldClientID
		if observation.ClientID != "" && observation.ClientID != heldID {
			clientID = observation.ClientID
		}
		if observation.HeldID != "" {
			heldID = observation.HeldID
		}
		if string(row.Phase) != observation.Phase || row.Detail != observation.Detail || clientID != row.ClientID || heldID != row.HeldClientID {
			if _, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, download.Phase(observation.Phase), func(update *ent.DownloadUpdateOne) {
				update.SetDetail(observation.Detail).SetClientID(clientID).SetHeldClientID(heldID)
				if effect != nil {
					update.SetSourcePath(effect.Source).SetLibraryPath(effect.Destination).
						SetSizeBytes(effect.Fingerprint.Size).SetSha256(effect.Fingerprint.SHA256)
				}
			}); err != nil {
				return err
			}
			if err := publishChange(ctx, tx, "activity", "download", row.ID, "updated", row.Version+1); err != nil {
				return err
			}
			if err := downloads.PublishObservation(ctx, tx, row, work.job.Args.Requester, observation.Phase, observation.Detail, Slot); err != nil {
				return err
			}
			if row.Phase == download.PhaseImporting && observation.Phase == string(download.PhaseImportBlocked) {
				if err := notifyImportRefused(ctx, tx, row, work.job.Args.Requester, observation.Detail, importpipeline.NextBlocked); err != nil {
					return err
				}
			}
			// A failed grab blocklists its release (EVL-058). A missing
			// torrent client or an indexer credential or definition failure is
			// a configuration gap, not a bad release.
			if observation.Phase == string(download.PhaseFailed) && row.Phase != download.PhaseFailed &&
				observation.Detail != "protocol_unsupported" && observation.Detail != "nzb_fetch_unavailable" && observation.Detail != "torrent_fetch_unavailable" &&
				!slices.Contains(downloads.ReleaseNeutralFailures, observation.Detail) {
				var failed error
				if work.job.Args.TorrentTarget != "" {
					failed = work.torrentFailed(ctx, tx, row, observation.Detail)
				} else if options, fromPolicy, err := downloads.PolicyFailOptions(ctx, tx, row.ID, observation.Detail); err != nil {
					failed = err
				} else if fromPolicy {
					failed = work.policyFailed(ctx, tx, row, downloads.NZBFastPolicySubject("movie"), observation.Detail, options)
				} else if failed = downloads.BlocklistDownload(ctx, tx, row, observation.Detail); failed == nil && work.job.Args.Requester == "" {
					// Automatic grabs search again (DLD-089 step 4).
					failed = work.app.requestTargetRedownloads(ctx, tx, row.ID, time.Now().UTC())
				}
				if failed != nil {
					return failed
				}
			}
			if observation.Phase == string(download.PhaseFailed) && row.Phase != download.PhaseFailed && work.job.Args.TorrentTarget == "" {
				if err := work.app.planFailedUsenetCleanup(ctx, tx, row.ID, observation.Detail); err != nil {
					return err
				}
			}
			// A failed grab promotes the slot's best fallback hold now (EVL-079).
			if observation.Phase == string(download.PhaseFailed) && row.Phase != download.PhaseFailed {
				// An import refusal that failed the download rejects its
				// pending targets with the refusal's code (DLD-086 step 3).
				if row.Phase == download.PhaseImporting {
					if err := failedImportTargets(ctx, tx, row, observation.Detail); err != nil {
						return err
					}
					if err := notifyImportRefused(ctx, tx, row, work.job.Args.Requester, observation.Detail, importpipeline.NextFail); err != nil {
						return err
					}
				}
				movieID, err := downloadrow.DownloadItemID(ctx, tx.Catalog, row.ID)
				if err != nil {
					return err
				}
				if err := work.app.promoteFallback(ctx, tx, movieID, time.Now()); err != nil {
					return err
				}
			}
		}
		if next != "" {
			args := work.job.Args
			args.Action = next
			_, err := work.app.enqueue(ctx, tx, args, delay)
			return err
		}
		return nil
	})
}

func (work attempt) inspectImportPayload(ctx context.Context, id, storage string) (placement.Effect, error) {
	return work.app.inspectPayload(ctx, nzbfast.MovieCategory, id, storage)
}

// inspectPayload fingerprints the one video of a finished Usenet download. The
// storage path must be the download's own directory in the given category.
func (app *App) inspectPayload(ctx context.Context, category, id, storage string) (placement.Effect, error) {
	dir, err := app.files.DownloadDir(storage, category, id)
	if err != nil {
		return placement.Effect{}, err
	}
	payload, err := app.files.DownloadFile(dir)
	if err != nil {
		return placement.Effect{}, err
	}
	fingerprint, err := app.files.Inspect(ctx, payload)
	if err != nil {
		return placement.Effect{}, err
	}
	return placement.Effect{ID: id, Source: payload, Fingerprint: fingerprint}, nil
}

func (work attempt) planImport(ctx context.Context, tx *store.Tx, movie *store.Movie, releaseTitle string, effect placement.Effect) (placement.Effect, error) {
	if !movie.Monitored {
		return placement.Effect{}, errUnsafeImportName
	}
	root, err := defaultMovieRoot(ctx, tx.Catalog)
	if ent.IsNotFound(err) {
		return placement.Effect{}, errUnsafeImportName
	}
	if err != nil {
		return placement.Effect{}, err
	}
	scheme, err := movieRootScheme(ctx, tx.Catalog, root)
	if err != nil {
		return placement.Effect{}, err
	}
	destination, _ := renderMovieScheme(scheme, namingMovie(work.app.releaseParser, movie, releaseTitle), filepath.Base(effect.Source))
	if destination == "" {
		return placement.Effect{}, errUnsafeImportName
	}
	effect.Destination = filepath.FromSlash(destination)
	return effect, nil
}

func (work attempt) importFile(ctx context.Context) error {
	work.app.rootMu.RLock()
	defer work.app.rootMu.RUnlock()
	row, err := work.app.store.Catalog.Download.Get(ctx, work.job.Args.Target)
	if err != nil {
		return err
	}
	if row.Phase != "importing" {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	movieID, err := downloadrow.DownloadItemID(ctx, work.app.store.Catalog, row.ID)
	if err != nil {
		return err
	}
	item, err := store.MovieByID(ctx, work.app.store.Catalog, movieID)
	if err != nil {
		return err
	}
	if !item.Monitored {
		return river.JobCancel(adoptedReadOnly())
	}
	if row.SourcePath == "" || row.LibraryPath == "" || row.Sha256 == "" {
		return errors.New("missing journaled import information")
	}
	root, err := defaultMovieRoot(ctx, work.app.store.Catalog)
	if err != nil {
		return err
	}
	effect := placement.Effect{
		ID: row.ID, Source: row.SourcePath, Destination: row.LibraryPath,
		Fingerprint: placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256},
		Mode:        importMode(work.job.Args.TorrentTarget != ""),
	}
	reserve, err := downloads.MinimumFreeBytes(ctx, work.app.store.Catalog)
	if err != nil {
		return err
	}
	// A sample is excluded before the upgrade and duplicate checks (IMP-031).
	runtime := 0
	if item.RuntimeMinutes != nil {
		runtime = *item.RuntimeMinutes
	}
	sample, err := work.app.checkSample(ctx, row, row.SourcePath, false, runtime)
	if err != nil {
		return err
	}
	switch {
	case sample.wait:
		return work.importRetry(ctx, row, sample.detail)
	case sample.detail != "":
		return work.refuseMovieImport(ctx, row, sample.detail, false)
	}
	// An upgrade replaces the slot's files (IMP-032, IMP-044).
	var upgrade *upgradePlan
	if slotID, err := downloadrow.DownloadItemSlot(ctx, work.app.store.Catalog, row.ID); err == nil {
		var code importpipeline.Code
		upgrade, code, err = work.planUpgrade(ctx, row, slotID, row.ID)
		if err != nil {
			return err
		}
		if code != "" {
			return work.refuseMovieImport(ctx, row, string(code), false)
		}
	} else if !errors.Is(err, downloadrow.ErrDownloadTargetsMissing) {
		return err
	}
	upgrade.apply(root.ID, &effect)
	effect.BeforeCopy = downloads.ImportSpaceCheck(availableDirectoryBytes, effect.Fingerprint.Size, reserve)
	transfer, err := work.placeImport(ctx, root, work.app.adoption, effect)
	if err != nil {
		if err := work.restoreUpgrade(upgrade); err != nil {
			return err
		}
	}
	if errors.Is(err, downloads.ErrMinimumFreeSpace) {
		return work.refuseMovieImport(ctx, row, downloads.ErrMinimumFreeSpace.Error(), true)
	}
	if errors.Is(err, placement.ErrConflict) {
		return work.refuseMovieImport(ctx, row, "library_path_conflict", false)
	}
	if err != nil {
		return err
	}
	// Each attached target gets its own file (EVL-090).
	placed, err := work.placeMovieTargets(ctx, row, item, root.ID, reserve)
	if err != nil {
		return err
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		retired, _, err := recordRetired(ctx, tx, upgrade, false, movieID, work.app.clock())
		if err != nil {
			return err
		}
		fileID, err := writeImportedFile(ctx, tx, root.ID, movieID, row.LibraryPath, row.SizeBytes, fileTransfer(transfer))
		if err != nil {
			return err
		}
		if err := work.enqueueRetireClean(ctx, tx, upgrade, movieID, row.ID); err != nil {
			return err
		}
		if err := work.enqueueRelease(ctx, tx, effect.Mode, releaseSourceAction, movieID, row.ID, root.ID); err != nil {
			return err
		}
		if err := work.app.enqueueMetadata(ctx, tx, writeMetadataAction, movieID, row.ID, work.job.Args.Owner, root.ID); err != nil {
			return err
		}
		if err := importMovieTargets(ctx, tx, row.ID, fileID); err != nil {
			return err
		}
		if err := recordMovieTargets(ctx, tx, row, movieID, placed); err != nil {
			return err
		}
		if err := downloadrow.TransitionDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, download.PhaseImported, "library_file_recorded"); err != nil {
			return err
		}
		if err := notifyImportCompleted(ctx, tx, row, work.job.Args.Requester, importStatusImported, sample.overrides...); err != nil {
			return err
		}
		if err := publishChange(ctx, tx, "activity", "download", row.ID, "updated", row.Version+1); err != nil {
			return err
		}
		if err := downloads.PublishImport(ctx, tx, row, work.job.Args.Requester, root.ID, Slot, transferMethod); err != nil {
			return err
		}
		if len(retired) > 0 {
			file, err := tx.Catalog.CatalogFile.Get(ctx, fileID)
			if err != nil {
				return err
			}
			if err := notifyUpgraded(ctx, tx, upgradeSubject(false, movieID, item.Slot), row, work.job.Args.Requester, file, retired); err != nil {
				return err
			}
		}
		if work.job.Args.TorrentTarget != "" {
			if err := work.startSeeding(ctx, tx, row); err != nil {
				return err
			}
		} else if err := work.app.planImportedUsenetCleanup(ctx, tx, row.ID); err != nil {
			return err
		}
		return publishFiles(ctx, tx, movieID)
	})
}

// refuseMovieImport applies the reason policy to a movie import refusal
// (DLD-086). retry says the refusal may clear by waiting; then a transient
// class snoozes the job with the DLD-085 backoff.
func (work attempt) refuseMovieImport(ctx context.Context, row *ent.Download, detail string, retry bool) error {
	l, err := decideRefusal(ctx, work.app.store.Catalog, row, detail)
	if err != nil {
		return err
	}
	switch {
	case retry && l.Next == importpipeline.NextRetry:
		return work.importRetry(ctx, row, detail)
	case l.Next == importpipeline.NextFail:
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "failed", Detail: detail}, nil, "", 0)
	case l.Next == importpipeline.NextImported:
		return work.complete(ctx, func(tx *store.Tx) error {
			updated, err := work.finishNotWanted(ctx, tx, row, l)
			if err != nil {
				return err
			}
			return publishChange(ctx, tx, "activity", "download", row.ID, "updated", updated.Version)
		})
	default:
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "import_blocked", Detail: detail}, nil, "", 0)
	}
}

// placeImport publishes a journaled file. The caller must ensure that root does
// not change meanwhile: hold rootMu for a movie root.
func (work attempt) placeImport(ctx context.Context, root *ent.RootFolder, adoption *libraryadoption.Library, effect placement.Effect) (placement.Transfer, error) {
	if root.ReadOnly || placement.OverlappingRoots(root.Path, work.app.stateDir) {
		return placement.Transfer{}, placement.ErrConflict
	}
	if err := adoption.CheckWrite(ctx, filepath.Join(root.Path, effect.Destination)); err != nil {
		return placement.Transfer{}, placement.ErrConflict
	}
	paths, err := work.app.store.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(root.ID)).Select(catalogfile.FieldPath).Strings(ctx)
	if err != nil {
		return placement.Transfer{}, err
	}
	key := placement.LibraryPathKey(effect.Destination)
	for _, path := range paths {
		other := placement.LibraryPathKey(path)
		if other == key && effect.Replaces {
			continue // the retire set's file, retired before the link
		}
		if other == key || strings.HasPrefix(other, key+"/") || strings.HasPrefix(key, other+"/") {
			return placement.Transfer{}, placement.ErrConflict
		}
	}
	effect.RootPath, effect.RootMarker = root.Path, root.Marker
	effect.AttemptID = uuid.New()
	release, err := work.holdRoot(ctx, root.ID)
	if err != nil {
		return placement.Transfer{}, err
	}
	defer release()
	work.app.SuppressWatch(root.ID, effect.Destination)
	return work.app.files.Commit(ctx, effect)
}

func (work attempt) reindex(ctx context.Context) error {
	work.app.rootMu.RLock()
	defer work.app.rootMu.RUnlock()
	movie, err := store.MovieByID(ctx, work.app.store.Catalog, work.job.Args.ItemID)
	if err != nil {
		return err
	}
	if !movie.Monitored {
		return river.JobCancel(adoptedReadOnly())
	}
	root, err := defaultMovieRoot(ctx, work.app.store.Catalog)
	if err != nil {
		return err
	}
	dir, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := placement.VerifyMarker(dir, root.Marker); err != nil {
		return err
	}
	title := movieBaseName(movie)
	files, err := placement.LibraryFiles(dir, func(path string) bool {
		base := filepath.Base(path)
		ext := filepath.Ext(base)
		return (strings.EqualFold(ext, ".mp4") || strings.EqualFold(ext, ".mkv")) && strings.EqualFold(strings.TrimSuffix(base, ext), title)
	})
	if err != nil {
		return err
	}
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return work.complete(ctx, func(tx *store.Tx) error {
		for _, path := range paths {
			if _, err := writeRootFile(ctx, tx, root.ID, movie.ID, path, files[path], catalogfile.SourceReindex); err != nil {
				return err
			}
		}
		return publishFiles(ctx, tx, movie.ID)
	})
}

func writeFile(ctx context.Context, tx *store.Tx, movieID int64, path string, size int64, source catalogfile.Source) error {
	root, err := defaultMovieRoot(ctx, tx.Catalog)
	if err != nil {
		return err
	}
	_, err = writeRootFile(ctx, tx, root.ID, movieID, path, size, source)
	return err
}

// writeRootFile records a movie file in the catalog (RDM-005) and returns
// its id.
func writeRootFile(ctx context.Context, tx *store.Tx, rootID string, movieID int64, path string, size int64, source catalogfile.Source) (int64, error) {
	return writeMovieFile(ctx, tx, movieID, store.MovieFileInput{RootID: rootID, Path: path, SizeBytes: size, Source: source})
}

// writeImportedFile records an imported movie file with its transfer method
// and source (IMP-055) and returns its id.
func writeImportedFile(ctx context.Context, tx *store.Tx, rootID string, movieID int64, path string, size int64, transfer store.FileTransfer) (int64, error) {
	return writeMovieFile(ctx, tx, movieID, store.MovieFileInput{RootID: rootID, Path: path, SizeBytes: size,
		Source: catalogfile.SourceImport, Transfer: transfer.Method, TransferSourceKey: transfer.SourceKey})
}

func writeMovieFile(ctx context.Context, tx *store.Tx, movieID int64, input store.MovieFileInput) (int64, error) {
	rootID, path, size := input.RootID, input.Path, input.SizeBytes
	existing, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(rootID), catalogfile.PathEQ(path)).Only(ctx)
	switch {
	case ent.IsNotFound(err):
		file, err := store.AddMovieFile(ctx, tx, movieID, input)
		if err != nil {
			return 0, err
		}
		return file.ID, nil
	case err != nil:
		return 0, err
	}
	owner, err := store.MovieFileByID(ctx, tx.Catalog, existing.ID)
	if ent.IsNotFound(err) || err == nil && owner.ItemID != movieID {
		return 0, errors.New("catalog path belongs to another movie")
	}
	if err != nil {
		return 0, err
	}
	if existing.SizeBytes != size {
		// A new file at a known path: drop the quality a rescan derived for
		// the old one, so evaluation parses the new name again.
		return existing.ID, existing.Update().SetSizeBytes(size).SetQuality("").Exec(ctx)
	}
	return existing.ID, nil
}

// importMovieTargets marks the Download's first target imported into its
// library file (DLD-047); each other target has its own file (EVL-090). A
// Download from before targets has none and is left as it is.
func importMovieTargets(ctx context.Context, tx *store.Tx, downloadID string, fileID int64) error {
	slot, err := downloadrow.DownloadItemSlot(ctx, tx.Catalog, downloadID)
	if errors.Is(err, downloadrow.ErrDownloadTargetsMissing) {
		return nil
	}
	if err != nil {
		return err
	}
	return downloadrow.ImportDownloadTarget(ctx, tx.Catalog, downloadID, slot, fileID)
}

func publishFiles(ctx context.Context, tx *store.Tx, id int64) error {
	if _, err := store.MovieFilesChanged(ctx, tx, id); err != nil {
		return err
	}
	files, err := store.MovieFilesOf(ctx, tx.Catalog, id)
	if err != nil {
		return err
	}
	item := strconv.FormatInt(id, 10)
	return publishChange(ctx, tx, "items", "item", item, "updated", int64(len(files))+1)
}

func movieBaseName(movie *store.Movie) string {
	return fmt.Sprintf("%s (%d)", movie.Title, movie.Year)
}
