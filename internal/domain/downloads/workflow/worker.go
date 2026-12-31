package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// Action runs with the original claimed attempt and its library keys.
type Action func(context.Context, Attempt) error

type Actions struct {
	SearchMovie          Action
	SearchEpisode        Action
	SearchSeason         Action
	DownloadEpisode      Action
	ImportEpisode        Action
	DownloadMovie        Action
	ImportMovie          Action
	Seed                 Action
	Reindex              Action
	ReleaseMovieSource   Action
	ReleaseEpisodeSource Action
	CleanupClient        Action
	CleanRetired         Action
	WriteMetadata        Action
	Extract              Action
	Process              Action
}

// KindActions contributes the actions implemented by a media kind to first_live.
type KindActions struct {
	Search, SearchSeason, Download, Import, Reindex, ReleaseSource     Action
	Seed, CleanupClient, CleanRetired, WriteMetadata, Extract, Process Action
}

// ComposeActions keeps the legacy action identifiers and selects a kind using
// the same fields as the persisted workflow envelope.
func ComposeActions(movie, tv KindActions) Actions {
	byItem := func(movie, tv Action) Action {
		return func(ctx context.Context, work Attempt) error {
			if work.Job.Args.ItemID != 0 {
				return movie(ctx, work)
			}
			return tv(ctx, work)
		}
	}
	return Actions{
		SearchMovie: movie.Search, SearchEpisode: tv.Search, SearchSeason: tv.SearchSeason,
		DownloadMovie: movie.Download, DownloadEpisode: tv.Download,
		ImportMovie: movie.Import, ImportEpisode: tv.Import, Reindex: movie.Reindex,
		ReleaseMovieSource: movie.ReleaseSource, ReleaseEpisodeSource: tv.ReleaseSource,
		Seed:          byItem(movie.Seed, tv.Seed),
		CleanupClient: byItem(movie.CleanupClient, tv.CleanupClient),
		CleanRetired:  byItem(movie.CleanRetired, tv.CleanRetired),
		WriteMetadata: func(ctx context.Context, work Attempt) error {
			if work.Job.Args.Action == importing.TVWriteMetadataAction {
				return tv.WriteMetadata(ctx, work)
			}
			return movie.WriteMetadata(ctx, work)
		},
		Extract: byItem(movie.Extract, tv.Extract),
		Process: byItem(movie.Process, tv.Process),
	}
}

type Worker struct {
	river.WorkerDefaults[Args]
	db           *store.Store
	nodeID       string
	reindexTitle ReindexTitle
	actions      Actions
}

func NewWorker(db *store.Store, nodeID string, reindexTitle ReindexTitle, actions Actions) *Worker {
	return &Worker{db: db, nodeID: nodeID, reindexTitle: reindexTitle, actions: actions}
}

func (*Worker) Name() string { return "workflow" }

func (worker *Worker) Register(r *registry.Registrar) error {
	return registry.Job(r, worker, registry.JobOptions{
		Queues:  []string{TVQueue, TVSeasonSearchQueue, downloads.ExtractQueue},
		Timeout: Timeout,
	})
}

// TVFileTimeout bounds a TV job that can hash or copy an episode.
const TVFileTimeout = 30 * time.Minute

// Timeout extends only the TV actions that can read a whole episode. Zero
// keeps the client's job timeout. River also waits this long before it rescues
// a running job whose process died.
func (*Worker) Timeout(job *river.Job[Args]) time.Duration {
	switch job.Args.Action {
	case TVSubmitAction, TVObserveAction, TVImportAction:
		return TVFileTimeout
	case downloads.ExtractAction, downloads.ProcessingResumeAction, downloads.ProcessingTimeoutAction:
		return downloads.ExtractTimeout
	default:
		return 0
	}
}

// Timeout gives the jobs health check the same deadline as the worker.
func Timeout(encoded []byte) time.Duration {
	var job river.Job[Args]
	if json.Unmarshal(encoded, &job.Args) != nil {
		return 0
	}
	return (*Worker)(nil).Timeout(&job)
}

func (worker *Worker) Work(ctx context.Context, job *river.Job[Args]) error {
	work := Attempt{Job: job}
	// The title key comes first: a job that waits for it snoozes without
	// taking its subject's fence from a running job.
	ctx, err := work.HoldLibraryKey(ctx, worker.db, worker.nodeID, worker.reindexTitle)
	if err != nil {
		return err
	}
	defer work.ReleaseKeys(ctx)
	// Library actions run in the io queue beside the default and tv queues'
	// jobs on the same subject (IMP-093). A job waits for a running holder
	// instead of taking its fence, which would fail the holder after its
	// external effects and repeat them on retry.
	subject := Subject(job.Args)
	if job.Args.Action == downloads.ClientCleanupAction && job.Args.ItemID == 0 {
		pack, loadErr := worker.db.Catalog.Download.Query().Where(download.IDEQ(job.Args.Target), download.HasTvPack(),
			download.Or(download.TorrentTargetIsNil(), download.TorrentTargetEQ(""))).Exist(ctx)
		if loadErr != nil {
			return loadErr
		}
		if pack {
			subject = PackSubmissionSubject(job.Args.Target)
		}
	}
	work.Fence, err = worker.db.ClaimIdle(ctx, subject, job.JobRow)
	if errors.Is(err, store.ErrSubjectBusy) {
		return libraryroots.KeyBusySnooze()
	}
	if err != nil {
		return err
	}
	return worker.Run(ctx, work)
}

// Subject names the durable fence that serializes a job with every other
// job about the same movie, TV search or TV download.
func Subject(args Args) string {
	switch args.Action {
	case TVSearchAction:
		return "tv_search:" + args.Target
	case TVSeasonSearchAction:
		return "tv_season_search:" + args.Requester + ":" + args.TVSeasonPlacement + ":" + args.Target + ":" + args.TVSeasonRoot
	case TVSubmitAction, TVObserveAction, TVImportAction, TVReleaseSourceAction, importing.TVWriteMetadataAction:
		return TVDownloadSubject(args.Target)
	case "seed", downloads.ExtractAction, downloads.ProcessingResumeAction, downloads.ProcessingTimeoutAction, downloads.ClientCleanupAction, importing.RetireCleanAction:
		if args.ItemID == 0 {
			return TVDownloadSubject(args.Target)
		}
		return "movie:" + strconv.FormatInt(args.ItemID, 10)
	default:
		return "movie:" + strconv.FormatInt(args.ItemID, 10)
	}
}

func (worker *Worker) Run(ctx context.Context, work Attempt) error {
	switch work.Job.Args.Action {
	case "search":
		return worker.actions.SearchMovie(ctx, work)
	case TVSearchAction:
		return worker.actions.SearchEpisode(ctx, work)
	case TVSeasonSearchAction:
		return worker.actions.SearchSeason(ctx, work)
	case TVSubmitAction, TVObserveAction:
		return worker.actions.DownloadEpisode(ctx, work)
	case TVImportAction:
		return worker.actions.ImportEpisode(ctx, work)
	case "submit", "observe":
		return worker.actions.DownloadMovie(ctx, work)
	case "import":
		return worker.actions.ImportMovie(ctx, work)
	case "seed":
		return worker.actions.Seed(ctx, work)
	case "reindex":
		return worker.actions.Reindex(ctx, work)
	case ReleaseSourceAction:
		return worker.actions.ReleaseMovieSource(ctx, work)
	case TVReleaseSourceAction:
		return worker.actions.ReleaseEpisodeSource(ctx, work)
	case downloads.ClientCleanupAction:
		return worker.actions.CleanupClient(ctx, work)
	case importing.RetireCleanAction:
		return worker.actions.CleanRetired(ctx, work)
	case importing.WriteMetadataAction, importing.TVWriteMetadataAction:
		return worker.actions.WriteMetadata(ctx, work)
	case downloads.ExtractAction:
		return worker.actions.Extract(ctx, work)
	case downloads.ProcessingResumeAction, downloads.ProcessingTimeoutAction:
		return worker.actions.Process(ctx, work)
	default:
		return river.JobCancel(errors.New("unknown Bonnyread job"))
	}
}

// TVDownloadSubject is the fence that every job for one TV download claims.
func TVDownloadSubject(id string) string { return "tv_download:" + id }

// PackSubmissionSubject also fences removal against the pack's first add.
func PackSubmissionSubject(id string) string { return "tv_pack:" + id }
