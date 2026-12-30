package app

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
	clientStop       = "stop"
	clientRelabel    = "relabel"
	clientReannounce = "reannounce"
	clientSkipFiles  = "skip_files"
)

// clientActionAttempts bounds retries of an action the client rejects.
const clientActionAttempts = 5

type clientActionArgs struct {
	// Client is the download client's id (movieTorrentClientID).
	Client   string `json:"client" river:"unique"`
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

func (clientActionArgs) Kind() string { return "client_action" }

func (clientActionArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: river.QueueDefault, Priority: 1, MaxAttempts: clientActionAttempts,
		// River requires Running among the unique states; an identical
		// action already running covers a new request.
		UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{rivertype.JobStateAvailable,
			rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateRunning, rivertype.JobStateScheduled}}}
}

// enqueueClientAction schedules a client action in the caller's transaction.
func (app *App) enqueueClientAction(ctx context.Context, tx *store.Tx, args clientActionArgs) error {
	_, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, nil)
	return err
}

type clientActionWorker struct {
	river.WorkerDefaults[clientActionArgs]
	app *App
}

func (w *clientActionWorker) Work(ctx context.Context, job *river.Job[clientActionArgs]) error {
	err := w.app.runClientAction(ctx, job.Args)
	switch {
	case err == nil:
		// Clients accept hash actions on items they no longer hold, so a
		// removed item needs no special case.
		return nil
	case errors.Is(err, dlclient.ErrUnsupported), errors.Is(err, errClientGone):
		// The client changed since the decision; nothing can apply it.
		return river.JobCancel(err)
	case job.Attempt >= job.MaxAttempts:
		if recordErr := w.app.recordClientActionFailed(ctx, job.Args, err); recordErr != nil {
			return errors.Join(err, recordErr)
		}
		return river.JobCancel(err)
	default:
		return err
	}
}

var errClientGone = errors.New("download client is no longer configured")

func (app *App) runClientAction(ctx context.Context, args clientActionArgs) error {
	if args.Client != torrenttransport.MovieClientID {
		return errClientGone
	}
	connection, err := app.torrentClient(ctx)
	if err != nil {
		return err
	}
	if connection == nil {
		return errClientGone
	}
	adapter, ref := connection.Adapter, dlclient.ClientRef(args.Ref)
	switch args.Action {
	case clientStop:
		return adapter.Stop(ctx, ref)
	case clientRelabel:
		return adapter.AddLabels(ctx, ref, []string{args.Label})
	case clientReannounce:
		return adapter.Reannounce(ctx, ref)
	case clientSkipFiles:
		return adapter.SkipFiles(ctx, ref, args.Files)
	default:
		return river.JobCancel(errors.New("unknown client action " + args.Action))
	}
}

// recordClientActionFailed records a policy action the client kept
// rejecting. Like a failed inline call before DLD-119, it ends the
// condition's episode so the next observation may fire the policy again, and
// a failed stop no longer counts as stopped by policy.
func (app *App) recordClientActionFailed(ctx context.Context, args clientActionArgs, cause error) error {
	if args.Condition == "" {
		slog.WarnContext(ctx, "Download client action failed", "download", args.Download, "action", args.Action, "error", cause)
		return nil
	}
	data, err := json.Marshal(map[string]any{"policyId": args.PolicyID, "action": args.Action, "label": args.Label})
	if err != nil {
		return err
	}
	return app.store.Transact(ctx, func(tx *store.Tx) error {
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
		if args.Action == clientStop {
			update.SetStoppedByPolicy(false)
		}
		if err := update.Exec(ctx); err != nil {
			return err
		}
		return tx.Catalog.DownloadEvent.Create().SetDownloadID(row.ID).SetType("policy_" + args.Action + "_failed").
			SetReason(args.Condition).SetDetail(args.Policy).SetData(data).Exec(ctx)
	})
}
