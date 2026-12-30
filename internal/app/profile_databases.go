package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/bundled"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
)

// PCD git lifecycle over HTTP and in jobs (07-profiles §3.2, §5.1, PRF-010,
// PRF-012, PRF-103). Linking validates the repository and queues the first
// pull; every pull and check runs as a durable pcd_sync job keyed by the
// database (the pcd.sync:<db> dedupe key), so at most one git job per
// database is queued or running cluster-wide. A minute schedule enqueues
// checks for auto and notify databases whose interval has passed.
//
// Access tokens (PRF-007) are stored as write-only secrets (IAM-006): every
// remote call tries anonymous access first and sends the token only when
// the remote asks for authentication. A token is added to the process
// redaction set whenever it is loaded and never appears in a response, an
// audit diff, a pull record or a log line.

const profileDatabaseTarget = "profile_database"

// pcdRemoteTimeout bounds the synchronous branch check of a link request.
const pcdRemoteTimeout = 30 * time.Second

// pcdSyncTimeout bounds one pull: fetch, replay, decode and apply.
const pcdSyncTimeout = 10 * time.Minute

type pcdSyncArgs struct {
	DatabaseID int64 `json:"databaseId" river:"unique"`
	// Commit pins a full commit; empty pulls the branch head.
	Commit  string `json:"commit,omitempty"`
	Trigger string `json:"trigger"`
	// CheckOnly records the remote head and pulls only under auto.
	CheckOnly bool `json:"checkOnly,omitempty"`
}

func (pcdSyncArgs) Kind() string { return "pcd_sync" }

// pcdPreviewArgs builds the update preview of Commit without pulling
// (PRF-094); unique per database and commit (PRF-103 pcd.preview key).
type pcdPreviewArgs struct {
	DatabaseID int64  `json:"databaseId" river:"unique"`
	Commit     string `json:"commit" river:"unique"`
}

func (pcdPreviewArgs) Kind() string { return "pcd_preview" }

type pcdScheduleArgs struct{}

func (pcdScheduleArgs) Kind() string { return "pcd_schedule" }

func pcdSyncUnique() river.UniqueOpts {
	return river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
		rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	}}
}

func (app *App) addProfileDatabaseWorkers(workers *river.Workers) {
	river.AddWorker(workers, &pcdSyncWorker{app: app})
	river.AddWorker(workers, &pcdPreviewWorker{app: app})
	river.AddWorker(workers, &pcdScheduleWorker{app: app})
	river.AddWorker(workers, &pcdDefaultsWorker{app: app})
	river.AddWorker(workers, &pcdPublishWorker{app: app})
	river.AddWorker(workers, &pcdExtensionWorker{app: app})
}

// defaultProfileDatabase is the database linked on first boot (PRF-014).
var defaultProfileDatabase = pcdstore.PcdLinkSpec{
	Name: "Dictionarry", ShortName: "dictionarry", RepoURL: "https://github.com/Dictionarry-Hub/database", Branch: "v2",
	Strategy: merge.StrategyOverride, Policy: pcddatabase.UpdatePolicyAuto, Priority: 1,
}

// loadBundledSnapshot reads the snapshot a release build embeds; tests
// replace it.
var loadBundledSnapshot = bundled.Load

type pcdDefaultsArgs struct{}

func (pcdDefaultsArgs) Kind() string { return "pcd_defaults" }

type pcdDefaultsWorker struct {
	river.WorkerDefaults[pcdDefaultsArgs]
	app *App
}

func (w *pcdDefaultsWorker) Timeout(*river.Job[pcdDefaultsArgs]) time.Duration { return pcdSyncTimeout }

func (w *pcdDefaultsWorker) Work(ctx context.Context, _ *river.Job[pcdDefaultsArgs]) error {
	return w.app.seedProfileDefaults(ctx)
}

// seedProfileDefaults creates Local and links the default database when no
// profile database exists (PRF-014, PRF-016). A build with a bundled
// snapshot applies it at once as a bundled database, without network
// (PRF-015); the queued link pull then fetches the branch and converts it
// to git. Without a snapshot the link pull is the first content, and the
// schedule retries it until a fetch succeeds.
func (app *App) seedProfileDefaults(ctx context.Context) error {
	snap, bundledOK, err := loadBundledSnapshot()
	if err != nil {
		slog.WarnContext(ctx, "bundled profile database snapshot unreadable; linking over the network", "error", err)
		bundledOK = false
	}
	spec := defaultProfileDatabase
	if bundledOK {
		spec.Kind, spec.RepoURL, spec.Branch = pcddatabase.KindBundled, snap.Repository, snap.Branch
	}
	id, err := app.pcdRepository().SeedPcdDefaults(ctx, spec)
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
				_, err = app.applyPrepared(ctx, row, pcdpull.TriggerBootstrap, prepared, "", started)
			}
		}
		if err != nil {
			failure := pcdstore.PcdPullFailure{DatabaseID: id, Trigger: pcdpull.TriggerBootstrap, Target: snap.Commit, Error: safeGitError(err)}
			var prepErr *pcd.PrepareError
			if errors.As(err, &prepErr) {
				failure.Blocked, failure.File = prepErr.Blocked, prepErr.File
			}
			// applyPrepared has already counted a failed apply, which is
			// the only failure here that is not a PrepareError.
			record := func() error { _, err := app.pcdRepository().RecordPcdPullFailure(ctx, failure); return err }
			if prepErr != nil {
				record = func() error { return app.recordPullFailure(ctx, spec.ShortName, failure, started) }
			}
			if recordErr := record(); recordErr != nil {
				return recordErr
			}
		}
	}
	_, err = app.store.Queue.Insert(ctx, pcdSyncArgs{DatabaseID: id, Trigger: string(pcdpull.TriggerLink)},
		&river.InsertOpts{UniqueOpts: pcdSyncUnique()})
	return err
}

type pcdSyncWorker struct {
	river.WorkerDefaults[pcdSyncArgs]
	app *App
}

func (w *pcdSyncWorker) Timeout(*river.Job[pcdSyncArgs]) time.Duration { return pcdSyncTimeout }

func (w *pcdSyncWorker) Work(ctx context.Context, job *river.Job[pcdSyncArgs]) error {
	args := job.Args
	trigger := pcdpull.Trigger(args.Trigger)
	if pcdpull.TriggerValidator(trigger) != nil {
		trigger = pcdpull.TriggerManual
	}
	if args.CheckOnly {
		return w.app.checkProfileDatabase(ctx, args.DatabaseID)
	}
	_, err := w.app.pullProfileDatabase(ctx, args.DatabaseID, trigger, args.Commit)
	return err
}

type pcdScheduleWorker struct {
	river.WorkerDefaults[pcdScheduleArgs]
	app *App
}

func (w *pcdScheduleWorker) Work(ctx context.Context, _ *river.Job[pcdScheduleArgs]) error {
	due, err := w.app.pcdRepository().PcdDatabasesDue(ctx, time.Now().UTC())
	if err != nil {
		return err
	}
	for _, row := range due {
		if _, err := w.app.store.Queue.Insert(ctx, pcdSyncArgs{DatabaseID: row.ID, Trigger: string(pcdpull.TriggerSchedule), CheckOnly: true},
			&river.InsertOpts{UniqueOpts: pcdSyncUnique()}); err != nil {
			return err
		}
	}
	return nil
}

// checkProfileDatabase records the branch head (PRF-010) and, under auto,
// pulls when it moved past the pin.
func (app *App) checkProfileDatabase(ctx context.Context, id int64) error {
	row, err := app.store.Catalog.PcdDatabase.Get(ctx, id)
	if err != nil {
		return ignoreMissing(err)
	}
	if row.RepoURL == nil || row.Kind == pcddatabase.KindLocal {
		return nil
	}
	started := time.Now()
	head, err := pcd.Head(ctx, pcdRemote(row), row.Branch)
	if err != nil {
		return app.recordPullFailure(ctx, row.ShortName, pcdstore.PcdPullFailure{
			DatabaseID: id, Trigger: pcdpull.TriggerSchedule, Error: safeGitError(err),
		}, started)
	}
	if err := app.pcdRepository().RecordPcdCheck(ctx, id, head); err != nil {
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
		return app.previewProfileDatabase(ctx, id, head)
	}
	if row.UpdatePolicy != pcddatabase.UpdatePolicyAuto {
		return nil
	}
	_, err = app.pullProfileDatabase(ctx, id, pcdpull.TriggerSchedule, head)
	return err
}

func ignoreMissing(err error) error {
	if ent.IsNotFound(err) {
		return nil
	}
	return err
}

// pullProfileDatabase runs a pull to commit, or to the branch head when
// commit is empty: prepare without a lock, then apply in one transaction
// (§5.1). A failed prepare is recorded and leaves the pin unchanged
// (PRF-024); it is not an error of the job, so it is not retried before
// the next schedule.
func (app *App) pullProfileDatabase(ctx context.Context, id int64, trigger pcdpull.Trigger, commit string) (pcdstore.PcdPullResult, error) {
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
	prepared, err := pcd.Prepare(ctx, pcdRemote(row), target, app.pcdRepository(), row.AppliedOps)
	if err != nil {
		failure := pcdstore.PcdPullFailure{DatabaseID: id, Trigger: trigger, Target: commit, Error: safeGitError(err)}
		var prepErr *pcd.PrepareError
		if errors.As(err, &prepErr) {
			failure.Blocked, failure.File = prepErr.Blocked, prepErr.File
		}
		if recordErr := app.recordPullFailure(ctx, row.ShortName, failure, started); recordErr != nil {
			return pcdstore.PcdPullResult{}, recordErr
		}
		slog.WarnContext(ctx, "profile database pull did not apply", "database", id, "blocked", failure.Blocked, "file", failure.File)
		return pcdstore.PcdPullResult{}, nil
	}
	remoteHead := ""
	if commit == "" {
		remoteHead = prepared.Commit
	}
	return app.applyPrepared(ctx, row, trigger, prepared, remoteHead, started)
}

// recordPullFailure records a pull that did not apply, with its
// notification when it newly blocks the database (PRF-109).
func (app *App) recordPullFailure(ctx context.Context, db string, failure pcdstore.PcdPullFailure, started time.Time) error {
	status := pcdpull.StatusFailed
	if failure.Blocked {
		status = pcdpull.StatusBlocked
	}
	failure.OnBlocked = notifyUpdateBlocked(failure)
	if _, err := app.pcdRepository().RecordPcdPullFailure(ctx, failure); err != nil {
		return err
	}
	metrics.Default.ObserveProfilePull(db, string(status), time.Since(started))
	return nil
}

// applyPrepared applies a prepared tree to a database.
func (app *App) applyPrepared(ctx context.Context, row *ent.PcdDatabase, trigger pcdpull.Trigger, prepared *pcd.Prepared, remoteHead string, started time.Time) (pcdstore.PcdPullResult, error) {
	apply := pullApply(row, trigger, prepared, remoteHead)
	apply.OnNewConflicts = notifyConflictsPending
	result, err := app.pcdRepository().ApplyPcdPull(ctx, apply)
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

// pcdRemote is the database's repository with its access token, which is
// added to the redaction set before any use (IAM-006).
func pcdRemote(row *ent.PcdDatabase) pcd.Remote {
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

// safeGitError is the stored and logged form of a git or replay error. It
// never contains a token (tokens are not sent) and names the failing step.
func safeGitError(err error) string {
	switch {
	case errors.Is(err, pcd.ErrAuthRequired):
		return "the repository needs an access token"
	case errors.Is(err, pcd.ErrRefNotFound):
		return "the repository has no such branch, tag or commit"
	}
	return metrics.Secrets.String(err.Error())
}

// ---- HTTP ---------------------------------------------------------------

func profileDatabaseBody(r pcdstore.PcdDatabaseSummary) gen.ProfileDatabase {
	body := gen.ProfileDatabase{
		Id: r.ID, Name: r.Name, ShortName: r.ShortName, Kind: gen.ProfileDatabaseKind(r.Kind),
		Strategy: gen.ProfileDatabaseStrategy(r.Strategy), Writable: r.Writable,
		EntityCount: r.EntityCount, PendingConflicts: r.PendingConflicts,
		CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
		Branch: "main", UpdatePolicy: gen.ProfileDatabaseUpdatePolicyAuto, CheckIntervalMin: 60, Health: gen.ProfileDatabaseHealthOk,
		ProfilarrCompatible: true,
	}
	row := r.Row
	if row == nil {
		return body
	}
	body.Branch, body.UpdatePolicy, body.CheckIntervalMin = row.Branch, gen.ProfileDatabaseUpdatePolicy(row.UpdatePolicy), row.CheckIntervalMin
	body.Health = gen.ProfileDatabaseHealth(row.Health)
	body.RepoUrl = nullableOf(row.RepoURL)
	body.PinnedCommit = nullableOf(row.PinnedCommit)
	body.RemoteHead = nullableOf(row.RemoteHead)
	body.SchemaVersion = nullableOf(row.SchemaVersion)
	body.ExtensionVersion = nullableOf(row.ExtensionVersion)
	body.ProfilarrCompatible = row.ExtensionVersion == nil
	body.LastError = nullableOf(row.LastError)
	body.Priority = nullableOf(row.Priority)
	body.HasAccessToken = row.AccessToken != nil && *row.AccessToken != ""
	body.GitAuthorName = nullableOf(row.GitAuthorName)
	body.GitAuthorEmail = nullableOf(row.GitAuthorEmail)
	if row.CheckedAt != nil {
		body.CheckedAt = nullable.NewNullableWithValue(row.CheckedAt.UTC())
	} else {
		body.CheckedAt = nullable.NewNullNullable[time.Time]()
	}
	return body
}

func nullableOf[T any](v *T) nullable.Nullable[T] {
	if v == nil {
		return nullable.NewNullNullable[T]()
	}
	return nullable.NewNullableWithValue(*v)
}

func (app *App) GetProfileDatabase(ctx context.Context, id int64) (gen.ProfileDatabase, error) {
	row, err := app.pcdRepository().ReadPcdDatabase(ctx, id)
	if err != nil {
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	}
	return profileDatabaseBody(row), nil
}

func (app *App) LinkProfileDatabase(ctx context.Context, input gen.ProfileDatabaseLinkInput) (gen.ProfileDatabase, error) {
	name, short := strings.TrimSpace(input.Name), strings.TrimSpace(input.ShortName)
	url := strings.TrimSpace(input.RepoUrl)
	branch := strings.TrimSpace(valueOf(input.Branch))
	if branch == "" {
		branch = "main"
	}
	switch {
	case name == "" || short == "":
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "invalid_profile_database", "Name and short name are required.")
	case pcd.CheckRemoteURL(url) != nil:
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "invalid_repository", "The repository must be an https URL without credentials, query or fragment.")
	}
	remoteCtx, cancel := context.WithTimeout(ctx, pcdRemoteTimeout)
	defer cancel()
	token := valueOf(input.AccessToken)
	metrics.Secrets.Add(token)
	if _, err := pcd.Head(remoteCtx, pcd.Remote{URL: url, Token: token}, branch); err != nil {
		switch {
		case errors.Is(err, pcd.ErrAuthRequired):
			return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "token_required", "The repository refused anonymous access. Enter an access token that can read it.")
		case errors.Is(err, pcd.ErrRefNotFound):
			return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "invalid_repository", "The repository or branch was not found.")
		}
		return gen.ProfileDatabase{}, problem(http.StatusBadGateway, "repository_unavailable", "The repository could not be reached.")
	}
	spec := pcdstore.PcdLinkSpec{Name: name, ShortName: short, RepoURL: url, Branch: branch, Priority: valueOf(input.Priority),
		CheckInterval: valueOf(input.CheckIntervalMin), Token: token,
		AuthorName: strings.TrimSpace(valueOf(input.GitAuthorName)), AuthorEmail: strings.TrimSpace(valueOf(input.GitAuthorEmail))}
	if input.Strategy != nil {
		spec.Strategy = merge.Strategy(*input.Strategy)
	}
	if input.UpdatePolicy != nil {
		spec.Policy = pcddatabase.UpdatePolicy(*input.UpdatePolicy)
	}
	var id int64
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		var err error
		if id, err = app.pcdRepository().LinkPcdDatabaseTx(ctx, tx, spec); err != nil {
			return err
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, pcdSyncArgs{DatabaseID: id, Trigger: string(pcdpull.TriggerLink)},
			&river.InsertOpts{UniqueOpts: pcdSyncUnique()}); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: profileDatabaseTarget + ".linked", TargetType: profileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"repoUrl": url, "branch": branch, "strategy": spec.Strategy, "updatePolicy": spec.Policy, "accessToken": token != ""}})
	})
	if ent.IsConstraintError(err) {
		return gen.ProfileDatabase{}, problem(http.StatusConflict, "conflict", "The name, short name or priority is already used by another profile database.")
	}
	if err != nil {
		return gen.ProfileDatabase{}, err
	}
	return app.GetProfileDatabase(ctx, id)
}

func (app *App) UpdateProfileDatabase(ctx context.Context, id int64, input gen.ProfileDatabaseSettingsInput) (gen.ProfileDatabase, error) {
	var settings pcdstore.PcdSettings
	diff := map[string]any{}
	if input.Strategy != nil {
		s := merge.Strategy(*input.Strategy)
		settings.Strategy, diff["strategy"] = &s, s
	}
	if input.UpdatePolicy != nil {
		p := pcddatabase.UpdatePolicy(*input.UpdatePolicy)
		settings.Policy, diff["updatePolicy"] = &p, p
	}
	if input.CheckIntervalMin != nil {
		settings.CheckInterval, diff["checkIntervalMin"] = input.CheckIntervalMin, *input.CheckIntervalMin
	}
	if input.Branch != nil {
		b := strings.TrimSpace(*input.Branch)
		if b == "" {
			return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "invalid_profile_database", "The branch must not be empty.")
		}
		settings.Branch, diff["branch"] = &b, b
	}
	if input.Priority != nil {
		settings.Priority, diff["priority"] = input.Priority, *input.Priority
	}
	if input.AccessToken != nil {
		token := strings.TrimSpace(*input.AccessToken)
		metrics.Secrets.Add(token)
		// The audit diff records only whether a token is stored (IAM-006).
		settings.Token, diff["accessToken"] = &token, token != ""
	}
	if input.GitAuthorName != nil {
		v := strings.TrimSpace(*input.GitAuthorName)
		settings.AuthorName, diff["gitAuthorName"] = &v, v
	}
	if input.GitAuthorEmail != nil {
		v := strings.TrimSpace(*input.GitAuthorEmail)
		settings.AuthorEmail, diff["gitAuthorEmail"] = &v, v
	}
	if input.Writable != nil {
		// Making a database take drafts is administration (OPN-205).
		if !httpapi.RequestMetaFrom(ctx).Principal.Can("profile:manage") {
			return gen.ProfileDatabase{}, problem(http.StatusForbidden, "forbidden", "Changing whether a database takes drafts needs the profile:manage permission.")
		}
		settings.Writable, diff["writable"] = input.Writable, *input.Writable
	}
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.PcdDatabase.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := app.pcdRepository().UpdatePcdSettingsTx(ctx, tx, id, settings); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: profileDatabaseTarget + ".updated", TargetType: profileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: row.Name, Outcome: auditevent.OutcomeOk, Diff: diff})
	})
	switch {
	case ent.IsConstraintError(err):
		return gen.ProfileDatabase{}, problem(http.StatusConflict, "conflict", "The priority is already used by another profile database.")
	case errors.Is(err, pcdstore.ErrPcdUnsupported):
		return gen.ProfileDatabase{}, problem(http.StatusConflict, "profile_database_unsupported", "This setting does not apply to this database: the Local database has no repository settings, and only a git database can be writable.")
	case err != nil:
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	}
	return app.GetProfileDatabase(ctx, id)
}

func (app *App) PullProfileDatabase(ctx context.Context, id int64, input gen.ProfileDatabasePullInput) (gen.ProfileDatabase, error) {
	return app.queueProfileDatabaseJob(ctx, id, "pull_queued", pcdSyncArgs{DatabaseID: id, Commit: valueOf(input.Commit), Trigger: string(pcdpull.TriggerManual)})
}

func (app *App) CheckProfileDatabase(ctx context.Context, id int64) (gen.ProfileDatabase, error) {
	return app.queueProfileDatabaseJob(ctx, id, "check_queued", pcdSyncArgs{DatabaseID: id, Trigger: string(pcdpull.TriggerManual), CheckOnly: true})
}

func (app *App) queueProfileDatabaseJob(ctx context.Context, id int64, action string, args pcdSyncArgs) (gen.ProfileDatabase, error) {
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.PcdDatabase.Get(ctx, id)
		if err != nil {
			return err
		}
		if row.Kind == pcddatabase.KindLocal || row.RepoURL == nil {
			return pcdstore.ErrPcdUnsupported
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{UniqueOpts: pcdSyncUnique()}); err != nil {
			return err
		}
		diff := map[string]any{}
		if args.Commit != "" {
			diff["commit"] = args.Commit
		}
		return audit.Record(identity.AuditRecord{Action: profileDatabaseTarget + "." + action, TargetType: profileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: row.Name, Outcome: auditevent.OutcomeOk, Diff: diff})
	})
	switch {
	case errors.Is(err, pcdstore.ErrPcdUnsupported):
		return gen.ProfileDatabase{}, problem(http.StatusConflict, "profile_database_unsupported", "The Local database has no upstream to pull.")
	case err != nil:
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	}
	return app.GetProfileDatabase(ctx, id)
}

const pcdPullsCursor = "pcd-pulls"

func (app *App) ListProfileDatabasePulls(ctx context.Context, id int64, params gen.ListProfileDatabasePullsParams) (gen.ProfileDatabasePullPage, error) {
	body := gen.ProfileDatabasePullPage{Items: []gen.ProfileDatabasePull{}, NextCursor: nullable.NewNullNullable[string]()}
	scope := fmt.Sprintf("%s:%d", pcdPullsCursor, id)
	before, err := pcdCursorPosition(params.Cursor, scope)
	if err != nil {
		return body, err
	}
	rows, next, err := app.pcdRepository().ListPcdPulls(ctx, id, before, pcdLimit(params.Limit))
	if err != nil {
		return body, profileDatabaseProblem(err)
	}
	for _, r := range rows {
		body.Items = append(body.Items, profilePullBody(r))
	}
	setPcdNextCursor(&body.NextCursor, scope, next)
	return body, nil
}

func profilePullBody(r *ent.PcdPull) gen.ProfileDatabasePull {
	s := r.Stats
	item := gen.ProfileDatabasePull{
		Id: r.ID, Trigger: gen.ProfileDatabasePullTrigger(r.Trigger), Status: gen.ProfileDatabasePullStatus(r.Status),
		StartedAt: r.StartedAt.UTC(), FromCommit: nullableOf(r.FromCommit), ToCommit: nullableOf(r.ToCommit),
		Added: s.Added, Changed: s.Changed, Removed: s.Removed, Detached: s.Detached, Unchanged: s.Unchanged, Conflicts: s.Conflicts,
		Renames: []struct {
			Journal bool                 `json:"journal"`
			Kind    gen.ProfileAggregate `json:"kind"`
			NewName string               `json:"newName"`
			OldName string               `json:"oldName"`
		}{},
		Notices: append([]string{}, s.Notices...),
		File:    optionalText(s.File), Error: optionalText(s.Error),
	}
	if r.FinishedAt != nil {
		item.FinishedAt = nullable.NewNullableWithValue(r.FinishedAt.UTC())
	} else {
		item.FinishedAt = nullable.NewNullNullable[time.Time]()
	}
	for _, rn := range s.Renames {
		item.Renames = append(item.Renames, struct {
			Journal bool                 `json:"journal"`
			Kind    gen.ProfileAggregate `json:"kind"`
			NewName string               `json:"newName"`
			OldName string               `json:"oldName"`
		}{Journal: rn.Journal, Kind: gen.ProfileAggregate(rn.Kind), NewName: rn.NewName, OldName: rn.OldName})
	}
	return item
}

func optionalText(s string) nullable.Nullable[string] {
	if s == "" {
		return nullable.NewNullNullable[string]()
	}
	return nullable.NewNullableWithValue(s)
}

const pcdEventsCursor = "pcd-events"

func (app *App) ListProfileDatabaseEvents(ctx context.Context, id int64, params gen.ListProfileDatabaseEventsParams) (gen.ProfileDatabaseEventPage, error) {
	body := gen.ProfileDatabaseEventPage{Items: []gen.ProfileDatabaseEvent{}, NextCursor: nullable.NewNullNullable[string]()}
	entity := valueOf(params.EntityId)
	scope := fmt.Sprintf("%s:%d:%d", pcdEventsCursor, id, entity)
	before, err := pcdCursorPosition(params.Cursor, scope)
	if err != nil {
		return body, err
	}
	rows, next, err := app.pcdRepository().ListPcdEvents(ctx, pcdstore.PcdEventFilter{DatabaseID: id, EntityID: entity, Before: before, Limit: pcdLimit(params.Limit)})
	if err != nil {
		return body, profileDatabaseProblem(err)
	}
	for _, r := range rows {
		detail := r.Detail
		if detail == nil {
			detail = map[string]any{}
		}
		body.Items = append(body.Items, gen.ProfileDatabaseEvent{Id: r.ID, Type: gen.ProfileDatabaseEventType(r.Type), At: r.At.UTC(),
			PullId: nullableOf(r.PullID), EntityId: nullableOf(r.EntityID), Detail: detail})
	}
	setPcdNextCursor(&body.NextCursor, scope, next)
	return body, nil
}

// UnlinkProfileDatabase deletes a database (PRF-013), moving its in-use
// entities to Local first when asked.
func (app *App) UnlinkProfileDatabase(ctx context.Context, id int64, moveInUse bool) (gen.ProfileDatabaseUnlinkResult, error) {
	var result pcdstore.PcdUnlinkResult
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		var err error
		if result, err = app.pcdRepository().UnlinkPcdDatabaseTx(ctx, tx, id, moveInUse); err != nil {
			return err
		}
		moved := make([]map[string]any, len(result.Moved))
		for i, m := range result.Moved {
			moved[i] = map[string]any{"from": m.From, "to": m.To, "name": m.Name}
		}
		return audit.Record(identity.AuditRecord{Action: profileDatabaseTarget + ".unlinked", TargetType: profileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: result.Name, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"moved": moved}})
	})
	var inUse *pcdstore.ErrPcdDatabaseInUse
	switch {
	case errors.As(err, &inUse):
		return gen.ProfileDatabaseUnlinkResult{}, problem(http.StatusConflict, "profile_database_in_use",
			"The database is in use: "+strings.Join(inUse.Referrers, "; ")+". Move the in-use profiles to Local to unlink it.")
	case errors.Is(err, pcdstore.ErrPcdUnsupported):
		return gen.ProfileDatabaseUnlinkResult{}, problem(http.StatusConflict, "profile_database_unsupported", "The Local database cannot be unlinked.")
	case err != nil:
		return gen.ProfileDatabaseUnlinkResult{}, profileDatabaseProblem(err)
	}
	type movedEntity = struct {
		FromEntityId int64                `json:"fromEntityId"`
		Kind         gen.ProfileAggregate `json:"kind"`
		Name         string               `json:"name"`
		ToEntityId   int64                `json:"toEntityId"`
	}
	body := gen.ProfileDatabaseUnlinkResult{Name: result.Name, Moved: make([]movedEntity, 0, len(result.Moved))}
	for _, m := range result.Moved {
		body.Moved = append(body.Moved, movedEntity{FromEntityId: m.From, Kind: gen.ProfileAggregate(m.Kind), Name: m.Name, ToEntityId: m.To})
	}
	return body, nil
}

type pcdPreviewWorker struct {
	river.WorkerDefaults[pcdPreviewArgs]
	app *App
}

func (w *pcdPreviewWorker) Timeout(*river.Job[pcdPreviewArgs]) time.Duration { return pcdSyncTimeout }

func (w *pcdPreviewWorker) Work(ctx context.Context, job *river.Job[pcdPreviewArgs]) error {
	return w.app.previewProfileDatabase(ctx, job.Args.DatabaseID, job.Args.Commit)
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
