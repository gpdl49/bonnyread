package downloads

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// Client actions (DLD-119): stop, relabel, reannounce and skip files run as
// their own idempotent jobs on any node, enqueued in the transaction that
// decides them, instead of inside the per-download observation job. A client
// that no longer has the item treats the action as done.
const (
	ClientStop       = "stop"
	ClientStart      = "start"
	ClientRelabel    = "relabel"
	ClientReannounce = "reannounce"
	ClientSkipFiles  = "skip_files"
)

// ClientActionAttempts bounds retries of an action the client rejects.
const ClientActionAttempts = 5

type ClientActionArgs struct {
	// Client is the download client's id (movieTorrentClientID).
	Client   string `json:"client" river:"unique"`
	Target   string `json:"target,omitempty" river:"unique"`
	Download string `json:"download" river:"unique"`
	Action   string `json:"action" river:"unique"`
	Ref      string `json:"ref" river:"unique"`
	Label    string `json:"label,omitempty" river:"unique"`
	Files    []int  `json:"files,omitempty" river:"unique"`
	// Condition and PolicyID name the policy decision behind a stop or
	// relabel, so a final failure can be recorded against it.
	Condition string `json:"condition,omitempty"`
	PolicyID  string `json:"policyId,omitempty"`
	Policy    string `json:"policy,omitempty"`
}

func (ClientActionArgs) Kind() string { return "client_action" }

func (ClientActionArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: river.QueueDefault, Priority: 1, MaxAttempts: ClientActionAttempts,
		// River requires Running among the unique states; an identical
		// action already running covers a new request.
		UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{rivertype.JobStateAvailable,
			rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateRunning, rivertype.JobStateScheduled}}}
}

// EnqueueClientAction schedules a client action in the caller's transaction.
func (jobs *Jobs) EnqueueClientAction(ctx context.Context, tx *store.Tx, args ClientActionArgs) error {
	row, err := tx.Catalog.Download.Get(ctx, args.Download)
	if err != nil {
		return err
	}
	args.Target = row.TorrentTarget
	_, err = jobs.store.Queue.InsertTx(ctx, tx.SQL, args, nil)
	return err
}

type clientActionWorker struct {
	river.WorkerDefaults[ClientActionArgs]
	jobs *Jobs
}

func (w *clientActionWorker) Work(ctx context.Context, job *river.Job[ClientActionArgs]) error {
	err := w.jobs.runClientAction(ctx, job.Args)
	switch {
	case err == nil:
		// Clients accept hash actions on items they no longer hold, so a
		// removed item needs no special case.
		return nil
	case errors.Is(err, ErrClientTargetChanged):
		if err := w.jobs.recordClientActionBlocked(ctx, job); err != nil {
			return err
		}
		return river.JobCancel(ErrClientTargetChanged)
	case errors.Is(err, dlclient.ErrUnsupported), errors.Is(err, errClientGone):
		// The client changed since the decision; nothing can apply it.
		return river.JobCancel(err)
	case job.Attempt >= job.MaxAttempts:
		if recordErr := w.jobs.RecordClientActionFailed(ctx, job.Args, err); recordErr != nil {
			return errors.Join(err, recordErr)
		}
		return river.JobCancel(err)
	default:
		return err
	}
}

var errClientGone = errors.New("download client is no longer configured")

func (jobs *Jobs) runClientAction(ctx context.Context, args ClientActionArgs) error {
	if args.Client != torrenttransport.MovieClientID {
		return errClientGone
	}
	row, err := jobs.store.Catalog.Download.Get(ctx, args.Download)
	if ent.IsNotFound(err) {
		return errClientGone
	}
	if err != nil {
		return err
	}
	target := args.Target
	if target == "" {
		target = row.TorrentTarget
	}
	if target == "" || target != row.TorrentTarget {
		return ErrClientTargetChanged
	}
	connection, err := jobs.connection(ctx)
	if err != nil {
		return err
	}
	if connection == nil || connection.Target != target {
		return ErrClientTargetChanged
	}
	adapter, ref := connection.Adapter, dlclient.ClientRef(args.Ref)
	switch args.Action {
	case ClientStop:
		return adapter.Stop(ctx, ref)
	case ClientStart:
		return adapter.Start(ctx, ref)
	case ClientRelabel:
		return adapter.AddLabels(ctx, ref, []string{args.Label})
	case ClientReannounce:
		return adapter.Reannounce(ctx, ref)
	case ClientSkipFiles:
		return adapter.SkipFiles(ctx, ref, args.Files)
	default:
		return river.JobCancel(errors.New("unknown client action " + args.Action))
	}
}

func (jobs *Jobs) recordClientActionBlocked(ctx context.Context, job *river.Job[ClientActionArgs]) error {
	args := job.Args
	return jobs.store.Transact(ctx, func(tx *store.Tx) error {
		if err := jobs.store.CheckAttempt(ctx, tx, job.JobRow); err != nil {
			return err
		}
		row, err := tx.Catalog.Download.Get(ctx, args.Download)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if args.Condition != "" {
			update := tx.Catalog.Download.UpdateOneID(row.ID).
				SetPolicyEpisodes(slices.DeleteFunc(slices.Clone(row.PolicyEpisodes), func(c string) bool { return c == args.Condition }))
			if args.Action == ClientStop {
				update.SetStoppedByPolicy(false)
			}
			if err := update.Exec(ctx); err != nil {
				return err
			}
		}
		return RecordClientTargetBlocked(ctx, tx, row.ID, args.Action)
	})
}

// RecordClientActionFailed records a policy action the client kept
// rejecting. Like a failed inline call before DLD-119, it ends the
// condition's episode so the next observation may fire the policy again, and
// a failed stop no longer counts as stopped by policy.
func (jobs *Jobs) RecordClientActionFailed(ctx context.Context, args ClientActionArgs, cause error) error {
	if args.Condition == "" {
		slog.WarnContext(ctx, "Download client action failed", "download", args.Download, "action", args.Action, "error", cause)
		return nil
	}
	data, err := json.Marshal(map[string]any{"policyId": args.PolicyID, "action": args.Action, "label": args.Label})
	if err != nil {
		return err
	}
	return jobs.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := tx.Catalog.Download.Get(ctx, args.Download)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		// Episodes and the stop flag are policy state, not lifecycle, so the
		// write does not move the row's version.
		update := tx.Catalog.Download.UpdateOneID(row.ID).
			SetPolicyEpisodes(slices.DeleteFunc(slices.Clone(row.PolicyEpisodes), func(c string) bool { return c == args.Condition }))
		if args.Action == ClientStop {
			update.SetStoppedByPolicy(false)
		}
		if err := update.Exec(ctx); err != nil {
			return err
		}
		return tx.Catalog.DownloadEvent.Create().SetDownloadID(row.ID).SetType("policy_" + args.Action + "_failed").
			SetReason(args.Condition).SetDetail(args.Policy).SetData(data).Exec(ctx)
	})
}
