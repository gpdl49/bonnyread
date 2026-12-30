package profiles

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdstore"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/riverqueue/river"
)

func (app *Service) DiscardProfileDatabaseDrafts(ctx context.Context, id int64, patchIDs []int64) error {
	return app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.PcdDatabase.Get(ctx, id)
		if err != nil {
			return err
		}
		n, err := app.repo.DiscardPcdDrafts(ctx, tx, id, patchIDs)
		if err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: ProfileDatabaseTarget + ".drafts_discarded", TargetType: ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: row.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"patchIds": patchIDs, "discarded": n}})
	})
}

func (app *Service) QueuePublish(ctx context.Context, args PublishArgs) error {
	id := args.DatabaseID
	// The selection is checked before the transaction: the plan reads
	// through the store, and SQLite has one connection.
	if row, err := app.store.Catalog.PcdDatabase.Get(ctx, id); err != nil {
		return err
	} else if row.Kind != pcddatabase.KindGit || row.RepoURL == nil || !row.Writable {
		return pcdstore.ErrPcdUnsupported
	}
	if _, err := app.repo.PlanPcdPublish(ctx, id, args.PatchIDs); err != nil {
		return err
	}
	return app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.PcdDatabase.Get(ctx, id)
		if err != nil {
			return err
		}
		if row.Kind != pcddatabase.KindGit || row.RepoURL == nil || !row.Writable {
			return pcdstore.ErrPcdUnsupported
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{MaxAttempts: 1, UniqueOpts: SyncUnique()}); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: ProfileDatabaseTarget + ".publish_queued", TargetType: ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: row.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"patchIds": args.PatchIDs, "message": args.Message}})
	})
}

type RepositoryPublishInput struct {
	Name, ShortName, RepoURL                           string
	Branch, AccessToken, GitAuthorName, GitAuthorEmail *string
}

// InitialPublishPlanError identifies failures before the first push.
type InitialPublishPlanError struct{ Err error }

func (e *InitialPublishPlanError) Error() string { return e.Err.Error() }
func (e *InitialPublishPlanError) Unwrap() error { return e.Err }

func (app *Service) PublishRepository(ctx context.Context, id int64, input RepositoryPublishInput, actor string) (pcdstore.PcdDatabaseSummary, error) {
	var empty pcdstore.PcdDatabaseSummary
	row, err := app.store.Catalog.PcdDatabase.Get(ctx, id)
	if err != nil {
		return empty, err
	}
	if row.Kind != pcddatabase.KindLocal {
		return empty, profileError("profile_database_unsupported", "Only the Local database is published to a new repository.")
	}
	if strings.TrimSpace(input.Name) == "" || strings.TrimSpace(input.ShortName) == "" {
		return empty, profileError("invalid_profile_database", "Name and short name are required.")
	}
	if err := pcd.CheckRemoteURL(input.RepoURL); err != nil {
		return empty, profileError("invalid_repository", "The repository must be an https URL without credentials, query or fragment.")
	}
	branch := valueOf(input.Branch)
	if branch == "" {
		branch = "main"
	}
	token := valueOf(input.AccessToken)
	remote := pcd.Remote{URL: input.RepoURL, Token: token}
	if token != "" {
		metrics.Secrets.Add(token)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*RemoteTimeout)
	defer cancel()
	plan, err := app.repo.PlanPcdPublish(ctx, id, nil)
	if err != nil {
		return empty, &InitialPublishPlanError{Err: err}
	}
	// The extension dependency makes the repository Profilarr-incompatible,
	// so it is declared only when something published needs it (PRF-063).
	target := pcd.EmitTarget{Extension: PlanNeedsExtension(plan)}
	op, _, err := app.EmitAndVerify(ctx, plan, nil, token, nil, input.Name, true, target)
	if err != nil {
		return empty, &InitialPublishPlanError{Err: err}
	}
	extensionURL := ""
	if target.Extension {
		extensionURL = app.extensionURL()
	}
	files, err := pcd.InitialFiles(input.Name, app.schemaURL(), extensionURL, op)
	if err != nil {
		return empty, err
	}
	author := pcdDefaultAuthor
	if input.GitAuthorName != nil && *input.GitAuthorName != "" {
		author.Name = *input.GitAuthorName
	}
	if input.GitAuthorEmail != nil && *input.GitAuthorEmail != "" {
		author.Email = *input.GitAuthorEmail
	}
	result := pcd.Push(ctx, pcd.PushRequest{Remote: remote, Branch: branch, Files: files,
		Message: "Publish " + input.Name, Author: author, When: time.Now().UTC()})
	if !result.Outcome.Landed() {
		if err := app.repo.RecordPcdPublishFailure(context.WithoutCancel(ctx), id, map[string]any{"stage": "push", "outcome": string(result.Outcome),
			"error": SafeGitError(result.Err), "commit": result.Commit},
			NotifyPublishFailed(actor, "push", string(result.Outcome))); err != nil {
			slog.ErrorContext(ctx, "the publish failure was not recorded", "database", id, "error", err)
		}
		switch {
		case errors.Is(result.Err, pcd.ErrRemoteNotEmpty):
			return empty, profileError("repository_not_empty", "The repository already has commits. Publish to an empty repository.")
		case errors.Is(result.Err, pcd.ErrAuthRequired):
			return empty, profileError("token_required", "The repository refused the push. Enter an access token that can write to it.")
		case result.Outcome == pcd.PushUnknown:
			return empty, profileError("publish_unknown", "The push outcome is unknown. Check the repository before publishing again.")
		}
		return empty, profileError("publish_failed", "The push failed: "+SafeGitError(result.Err))
	}
	spec := pcdstore.PcdLinkSpec{Name: input.Name, ShortName: input.ShortName, RepoURL: input.RepoURL, Branch: branch, Token: token,
		AuthorName: valueOf(input.GitAuthorName), AuthorEmail: valueOf(input.GitAuthorEmail)}
	err = app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		return audit.Record(identity.AuditRecord{Action: ProfileDatabaseTarget + ".published_repository", TargetType: ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: input.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"repoUrl": input.RepoURL, "branch": branch, "commit": result.Commit, "accessToken": token != ""}})
	})
	if err != nil {
		return empty, err
	}
	if err := app.repo.ConvertPcdLocalToGit(ctx, id, spec); err != nil {
		return empty, err
	}
	if _, err := app.PullProfileDatabase(ctx, id, pcdpull.TriggerPublish, result.Commit); err != nil {
		slog.WarnContext(ctx, "the pull after the first publish failed; the next pull applies it", "database", id, "error", SafeGitError(err))
	}
	if err := app.repo.RecordPcdPublished(ctx, plan, result.Commit, string(result.Outcome)); err != nil {
		return empty, err
	}
	return app.repo.ReadPcdDatabase(ctx, id)
}
