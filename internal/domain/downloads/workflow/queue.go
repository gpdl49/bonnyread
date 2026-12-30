package workflow

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type dedupePolicy int

const (
	whilePending dedupePolicy = iota + 1
	whilePendingOrRunning
)

// The first-live River kind dispatches several logical job kinds by action.
var workDedupePolicies = map[string]dedupePolicy{
	"search":                        whilePendingOrRunning,
	TVSearchAction:                  whilePendingOrRunning,
	TVSeasonSearchAction:            whilePendingOrRunning,
	TVSubmitAction:                  whilePending,
	TVObserveAction:                 whilePending,
	TVImportAction:                  whilePendingOrRunning,
	"submit":                        whilePending,
	"observe":                       whilePending,
	"import":                        whilePendingOrRunning,
	"reindex":                       whilePendingOrRunning,
	"seed":                          whilePending,
	ReleaseSourceAction:             whilePending,
	TVReleaseSourceAction:           whilePending,
	importing.WriteMetadataAction:   whilePending,
	downloads.ClientCleanupAction:   whilePending,
	importing.RetireCleanAction:     whilePending,
	importing.TVWriteMetadataAction: whilePending,
	// Extraction and the processing hold (05-downloads §10, §11).
	downloads.ExtractAction:           whilePending,
	downloads.ProcessingResumeAction:  whilePending,
	downloads.ProcessingTimeoutAction: whilePending,
}

// TVQueue runs TV episode acquisition actions. The River kind stays first_live, so an older
// node still recognizes the jobs when it rescues or lists them, but it does
// not work this queue and so never claims an action it cannot run.
const TVQueue = "tv"

func Queue(args Args) string {
	// Library file work runs in the io queue (IMP-093).
	if IsLibraryAction(args.Action) {
		return IOQueue
	}
	// A client_cleanup job of a TV download carries no item.
	if args.Action == downloads.ClientCleanupAction && args.ItemID == 0 {
		return TVQueue
	}
	switch args.Action {
	case TVSearchAction, TVSubmitAction, TVObserveAction:
		return TVQueue
	case TVSeasonSearchAction:
		return TVSeasonSearchQueue
	case downloads.ExtractAction, downloads.ProcessingResumeAction, downloads.ProcessingTimeoutAction:
		return downloads.ExtractQueue
	default:
		return river.QueueDefault
	}
}

func Enqueue(ctx context.Context, db *store.Store, tx *store.Tx, args Args, delay time.Duration, metadata func(Args) []byte) (*rivertype.JobRow, error) {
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
	if args.Action == TVSeasonSearchAction {
		match = match.Where(`args ->> 'requester' = @requester AND args ->> 'tvSeasonPlacement' = @placement AND args ->> 'tvSeasonRoot' = @root`,
			river.NamedArgs{"requester": args.Requester, "placement": args.TVSeasonPlacement, "root": args.TVSeasonRoot})
	}
	existing, err := db.Queue.JobListTx(ctx, tx.SQL, match.States(states...))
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
		running, err := db.Queue.JobListTx(ctx, tx.SQL, match.States(rivertype.JobStateRunning))
		if err != nil {
			return nil, err
		}
		if len(running.Jobs) != 0 {
			args.AfterJobID = running.Jobs[0].ID
		}
	}
	opts := &river.InsertOpts{
		Queue:       Queue(args),
		Metadata:    metadata(args),
		MaxAttempts: 12,
		UniqueOpts:  river.UniqueOpts{ByArgs: true, ByState: active},
	}
	if delay > 0 {
		opts.ScheduledAt = time.Now().UTC().Add(delay)
	}
	result, err := db.Queue.InsertTx(ctx, tx.SQL, args, opts)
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
