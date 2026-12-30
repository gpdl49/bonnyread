package profiles

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

const ProfileDatabaseTarget = "profile_database"

// RemoteTimeout bounds the synchronous branch check of a link request.
const RemoteTimeout = 30 * time.Second

// pcdSyncTimeout bounds one pull: fetch, replay, decode and apply.
const pcdSyncTimeout = 10 * time.Minute

type SyncArgs struct {
	DatabaseID int64 `json:"databaseId" river:"unique"`
	// Commit pins a full commit; empty pulls the branch head.
	Commit  string `json:"commit,omitempty"`
	Trigger string `json:"trigger"`
	// CheckOnly records the remote head and pulls only under auto.
	CheckOnly bool `json:"checkOnly,omitempty"`
}

func (SyncArgs) Kind() string { return "pcd_sync" }

// PreviewArgs builds the update preview of Commit without pulling
// (PRF-094); unique per database and commit (PRF-103 pcd.preview key).
type PreviewArgs struct {
	DatabaseID int64  `json:"databaseId" river:"unique"`
	Commit     string `json:"commit" river:"unique"`
}

func (PreviewArgs) Kind() string { return "pcd_preview" }

type ScheduleArgs struct{}

func (ScheduleArgs) Kind() string { return "pcd_schedule" }

func SyncUnique() river.UniqueOpts {
	return river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
		rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	}}
}

// defaultProfileDatabase is the database linked on first boot (PRF-014).
var defaultProfileDatabase = pcdstore.PcdLinkSpec{
	Name: "Dictionarry", ShortName: "dictionarry", RepoURL: "https://github.com/Dictionarry-Hub/database", Branch: "v2",
	Strategy: merge.StrategyOverride, Policy: pcddatabase.UpdatePolicyAuto, Priority: 1,
}

type DefaultsArgs struct{}

func (DefaultsArgs) Kind() string { return "pcd_defaults" }

type pcdDefaultsWorker struct {
	river.WorkerDefaults[DefaultsArgs]
	app *Service
}

func (w *pcdDefaultsWorker) Timeout(*river.Job[DefaultsArgs]) time.Duration { return pcdSyncTimeout }

func (w *pcdDefaultsWorker) Work(ctx context.Context, _ *river.Job[DefaultsArgs]) error {
	return w.app.SeedProfileDefaults(ctx)
}

// SeedProfileDefaults creates Local and links the default database when no
// profile database exists (PRF-014, PRF-016). A build with a bundled
// snapshot applies it at once as a bundled database, without network
// (PRF-015); the queued link pull then fetches the branch and converts it
// to git. Without a snapshot the link pull is the first content, and the
// schedule retries it until a fetch succeeds.
func (app *Service) SeedProfileDefaults(ctx context.Context) error {
	snap, bundledOK, err := app.loadSnapshot()
	if err != nil {
		slog.WarnContext(ctx, "bundled profile database snapshot unreadable; linking over the network", "error", err)
		bundledOK = false
	}
	spec := defaultProfileDatabase
	if bundledOK {
		spec.Kind, spec.RepoURL, spec.Branch = pcddatabase.KindBundled, snap.Repository, snap.Branch
	}
	id, err := app.repo.SeedPcdDefaults(ctx, spec)
	if err != nil || id == 0 {
		return err
	}
	slog.InfoContext(ctx, "linked the default profile database", "database", id, "repository", spec.RepoURL, "bundled", bundledOK)
	if bundledOK {
		started := time.Now()
		prepared, err := pcd.PrepareOffline(ctx, pcd.Snapshot{Commit: snap.Commit, Files: snap.Database}, snap.SchemaTag, snap.SchemaCommit, snap.Schema, nil)
		if err == nil {
			var row *ent.PcdDatabase
			if row, err = app.store.Catalog.PcdDatabase.Get(ctx, id); err == nil {
				_, err = app.ApplyPrepared(ctx, row, pcdpull.TriggerBootstrap, prepared, "", started)
			}
		}
		if err != nil {
			failure := pcdstore.PcdPullFailure{DatabaseID: id, Trigger: pcdpull.TriggerBootstrap, Target: snap.Commit, Error: SafeGitError(err)}
			var prepErr *pcd.PrepareError
			if errors.As(err, &prepErr) {
				failure.Blocked, failure.File = prepErr.Blocked, prepErr.File
			}
			// ApplyPrepared has already counted a failed apply, which is
			// the only failure here that is not a PrepareError.
			record := func() error { _, err := app.repo.RecordPcdPullFailure(ctx, failure); return err }
			if prepErr != nil {
				record = func() error { return app.RecordPullFailure(ctx, spec.ShortName, failure, started) }
			}
			if recordErr := record(); recordErr != nil {
				return recordErr
			}
		}
	}
	_, err = app.store.Queue.Insert(ctx, SyncArgs{DatabaseID: id, Trigger: string(pcdpull.TriggerLink)},
		&river.InsertOpts{UniqueOpts: SyncUnique()})
	return err
}

type pcdSyncWorker struct {
	river.WorkerDefaults[SyncArgs]
	app *Service
}

func (w *pcdSyncWorker) Timeout(*river.Job[SyncArgs]) time.Duration { return pcdSyncTimeout }

func (w *pcdSyncWorker) Work(ctx context.Context, job *river.Job[SyncArgs]) error {
	args := job.Args
	trigger := pcdpull.Trigger(args.Trigger)
	if pcdpull.TriggerValidator(trigger) != nil {
		trigger = pcdpull.TriggerManual
	}
	if args.CheckOnly {
		return w.app.CheckProfileDatabase(ctx, args.DatabaseID)
	}
	_, err := w.app.PullProfileDatabase(ctx, args.DatabaseID, trigger, args.Commit)
	return err
}

type pcdScheduleWorker struct {
	river.WorkerDefaults[ScheduleArgs]
	app *Service
}

func (w *pcdScheduleWorker) Work(ctx context.Context, _ *river.Job[ScheduleArgs]) error {
	due, err := w.app.repo.PcdDatabasesDue(ctx, time.Now().UTC())
	if err != nil {
		return err
	}
	for _, row := range due {
		if _, err := w.app.store.Queue.Insert(ctx, SyncArgs{DatabaseID: row.ID, Trigger: string(pcdpull.TriggerSchedule), CheckOnly: true},
			&river.InsertOpts{UniqueOpts: SyncUnique()}); err != nil {
			return err
		}
	}
	return nil
}

// CheckProfileDatabase records the branch head (PRF-010) and, under auto,
// pulls when it moved past the pin.
func (app *Service) CheckProfileDatabase(ctx context.Context, id int64) error {
	row, err := app.store.Catalog.PcdDatabase.Get(ctx, id)
	if err != nil {
		return ignoreMissing(err)
	}
	if row.RepoURL == nil || row.Kind == pcddatabase.KindLocal {
		return nil
	}
	started := time.Now()
	head, err := pcd.Head(ctx, PcdRemote(row), row.Branch)
	if err != nil {
		return app.RecordPullFailure(ctx, row.ShortName, pcdstore.PcdPullFailure{
			DatabaseID: id, Trigger: pcdpull.TriggerSchedule, Error: SafeGitError(err),
		}, started)
	}
	if err := app.repo.RecordPcdCheck(ctx, id, head); err != nil {
		return err
	}
	pinned := ""
	if row.PinnedCommit != nil {
		pinned = *row.PinnedCommit
	}
	if head == pinned {
		return nil
	}
	if row.UpdatePolicy == pcddatabase.UpdatePolicyNotify {
		// notify: build the update preview of the new head (PRF-094).
		if row.UpdatePreview != nil && row.UpdatePreview.Commit == head {
			return nil
		}
		return app.PreviewProfileDatabase(ctx, id, head)
	}
	if row.UpdatePolicy != pcddatabase.UpdatePolicyAuto {
		return nil
	}
	_, err = app.PullProfileDatabase(ctx, id, pcdpull.TriggerSchedule, head)
	return err
}

func ignoreMissing(err error) error {
	if ent.IsNotFound(err) {
		return nil
	}
	return err
}

// PullProfileDatabase runs a pull to commit, or to the branch head when
// commit is empty: prepare without a lock, then apply in one transaction
// (§5.1). A failed prepare is recorded and leaves the pin unchanged
// (PRF-024); it is not an error of the job, so it is not retried before
// the next schedule.
func (app *Service) PullProfileDatabase(ctx context.Context, id int64, trigger pcdpull.Trigger, commit string) (pcdstore.PcdPullResult, error) {
	row, err := app.store.Catalog.PcdDatabase.Get(ctx, id)
	if err != nil {
		return pcdstore.PcdPullResult{}, ignoreMissing(err)
	}
	if row.RepoURL == nil || row.Kind == pcddatabase.KindLocal {
		return pcdstore.PcdPullResult{}, fmt.Errorf("%w: database %d has no repository", pcdstore.ErrPcdUnsupported, id)
	}
	target := pcd.Target{Branch: row.Branch, Commit: commit}
	if commit != "" {
		target.Branch = ""
	}
	started := time.Now()
	prepared, err := pcd.Prepare(ctx, PcdRemote(row), target, app.repo, row.AppliedOps)
	if err != nil {
		failure := pcdstore.PcdPullFailure{DatabaseID: id, Trigger: trigger, Target: commit, Error: SafeGitError(err)}
		var prepErr *pcd.PrepareError
		if errors.As(err, &prepErr) {
			failure.Blocked, failure.File = prepErr.Blocked, prepErr.File
		}
		if recordErr := app.RecordPullFailure(ctx, row.ShortName, failure, started); recordErr != nil {
			return pcdstore.PcdPullResult{}, recordErr
		}
		slog.WarnContext(ctx, "profile database pull did not apply", "database", id, "blocked", failure.Blocked, "file", failure.File)
		return pcdstore.PcdPullResult{}, nil
	}
	remoteHead := ""
	if commit == "" {
		remoteHead = prepared.Commit
	}
	return app.ApplyPrepared(ctx, row, trigger, prepared, remoteHead, started)
}

// RecordPullFailure records a pull that did not apply, with its
// notification when it newly blocks the database (PRF-109).
func (app *Service) RecordPullFailure(ctx context.Context, db string, failure pcdstore.PcdPullFailure, started time.Time) error {
	status := pcdpull.StatusFailed
	if failure.Blocked {
		status = pcdpull.StatusBlocked
	}
	failure.OnBlocked = notifyUpdateBlocked(failure)
	if _, err := app.repo.RecordPcdPullFailure(ctx, failure); err != nil {
		return err
	}
	metrics.Default.ObserveProfilePull(db, string(status), time.Since(started))
	return nil
}

// ApplyPrepared applies a prepared tree to a database.
func (app *Service) ApplyPrepared(ctx context.Context, row *ent.PcdDatabase, trigger pcdpull.Trigger, prepared *pcd.Prepared, remoteHead string, started time.Time) (pcdstore.PcdPullResult, error) {
	apply := pullApply(row, trigger, prepared, remoteHead)
	apply.OnNewConflicts = notifyConflictsPending
	result, err := app.repo.ApplyPcdPull(ctx, apply)
	if err != nil {
		// A stale pin means another pull got there first; anything else
		// failed this one, though no pull record survives the rollback.
		if !errors.Is(err, pcdstore.ErrPcdStalePin) {
			metrics.Default.ObserveProfilePull(row.ShortName, string(pcdpull.StatusFailed), time.Since(started))
		}
		return pcdstore.PcdPullResult{}, err
	}
	metrics.Default.ObserveProfilePull(row.ShortName, string(result.Status), time.Since(started))
	slog.InfoContext(ctx, "profile database pulled", "database", row.ID, "status", result.Status, "commit", prepared.Commit,
		"added", result.Stats.Added, "changed", result.Stats.Changed, "removed", result.Stats.Removed,
		"detached", result.Stats.Detached, "renames", len(result.Stats.Renames), "conflicts", result.Stats.Conflicts)
	return result, nil
}

// pullApply is the apply input of a prepared tree.
func pullApply(row *ent.PcdDatabase, trigger pcdpull.Trigger, prepared *pcd.Prepared, remoteHead string) pcdstore.PcdPullApply {
	docs := make([]pcdstore.PcdPullDoc, len(prepared.Docs))
	for i, doc := range prepared.Docs {
		docs[i] = pcdstore.PcdPullDoc{Kind: doc.Kind, Name: doc.Name, Encode: doc.Encode}
	}
	dep := prepared.Dependency
	return pcdstore.PcdPullApply{
		DatabaseID: row.ID, ExpectedPinRevision: row.PinRevision, Trigger: trigger,
		Commit: prepared.Commit, AppliedOps: prepared.AppliedOps, Manifest: string(prepared.Files["pcd.json"]),
		SchemaVersion: dep.Tag, RemoteHead: remoteHead, Docs: docs, Renames: prepared.Renames, Notices: prepared.Notices,
		Tree:       pcdstore.PcdTree{Commit: prepared.Commit, Files: prepared.Files},
		Dependency: &pcdstore.PcdDependencyTree{URL: dep.URL, Tag: dep.Tag, PcdTree: pcdstore.PcdTree{Commit: dep.Commit, Files: prepared.DependencyFiles}},
		Extension:  extensionTree(prepared),
	}
}

// PcdRemote is the database's repository with its access token, which is
// added to the redaction set before any use (IAM-006).
func PcdRemote(row *ent.PcdDatabase) pcd.Remote {
	remote := pcd.Remote{}
	if row.RepoURL != nil {
		remote.URL = *row.RepoURL
	}
	if row.AccessToken != nil {
		remote.Token = *row.AccessToken
		metrics.Secrets.Add(remote.Token)
	}
	return remote
}

// SafeGitError is the stored and logged form of a git or replay error. It
// never contains a token (tokens are not sent) and names the failing step.
func SafeGitError(err error) string {
	switch {
	case errors.Is(err, pcd.ErrAuthRequired):
		return "the repository needs an access token"
	case errors.Is(err, pcd.ErrRefNotFound):
		return "the repository has no such branch, tag or commit"
	}
	return metrics.Secrets.String(err.Error())
}

type pcdPreviewWorker struct {
	river.WorkerDefaults[PreviewArgs]
	app *Service
}

func (w *pcdPreviewWorker) Timeout(*river.Job[PreviewArgs]) time.Duration { return pcdSyncTimeout }

func (w *pcdPreviewWorker) Work(ctx context.Context, job *river.Job[PreviewArgs]) error {
	return w.app.PreviewProfileDatabase(ctx, job.Args.DatabaseID, job.Args.Commit)
}

// extensionTree is the prepared extension schema tree, or nil when the
// manifest does not declare it (PRF-067).
func extensionTree(prepared *pcd.Prepared) *pcdstore.PcdDependencyTree {
	ext := prepared.Extension
	if ext == nil {
		return nil
	}
	return &pcdstore.PcdDependencyTree{URL: ext.URL, Tag: ext.Tag, PcdTree: pcdstore.PcdTree{Commit: ext.Commit, Files: prepared.ExtensionFiles}}
}
