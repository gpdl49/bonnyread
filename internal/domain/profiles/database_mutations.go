package profiles

import (
	"context"
	"errors"
	"fmt"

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

func (app *Service) LinkProfileDatabase(ctx context.Context, spec pcdstore.PcdLinkSpec) (int64, error) {
	remoteCtx, cancel := context.WithTimeout(ctx, RemoteTimeout)
	defer cancel()
	token := spec.Token
	metrics.Secrets.Add(token)
	if _, err := pcd.Head(remoteCtx, pcd.Remote{URL: spec.RepoURL, Token: token}, spec.Branch); err != nil {
		switch {
		case errors.Is(err, pcd.ErrAuthRequired):
			return 0, profileError("token_required", "The repository refused anonymous access. Enter an access token that can read it.")
		case errors.Is(err, pcd.ErrRefNotFound):
			return 0, profileError("invalid_repository", "The repository or branch was not found.")
		}
		return 0, profileError("repository_unavailable", "The repository could not be reached.")
	}

	var id int64
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		var err error
		if id, err = app.repo.LinkPcdDatabaseTx(ctx, tx, spec); err != nil {
			return err
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, SyncArgs{DatabaseID: id, Trigger: string(pcdpull.TriggerLink)},
			&river.InsertOpts{UniqueOpts: SyncUnique()}); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: ProfileDatabaseTarget + ".linked", TargetType: ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: spec.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"repoUrl": spec.RepoURL, "branch": spec.Branch, "strategy": spec.Strategy, "updatePolicy": spec.Policy, "accessToken": token != ""}})
	})

	return id, err
}

func (app *Service) UpdateProfileDatabase(ctx context.Context, id int64, settings pcdstore.PcdSettings, diff map[string]any) error {
	return app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.PcdDatabase.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := app.repo.UpdatePcdSettingsTx(ctx, tx, id, settings); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: ProfileDatabaseTarget + ".updated", TargetType: ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: row.Name, Outcome: auditevent.OutcomeOk, Diff: diff})
	})
}

func (app *Service) QueueProfileDatabaseJob(ctx context.Context, id int64, action string, args SyncArgs) error {
	return app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.PcdDatabase.Get(ctx, id)
		if err != nil {
			return err
		}
		if row.Kind == pcddatabase.KindLocal || row.RepoURL == nil {
			return pcdstore.ErrPcdUnsupported
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{UniqueOpts: SyncUnique()}); err != nil {
			return err
		}
		diff := map[string]any{}
		if args.Commit != "" {
			diff["commit"] = args.Commit
		}
		return audit.Record(identity.AuditRecord{Action: ProfileDatabaseTarget + "." + action, TargetType: ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: row.Name, Outcome: auditevent.OutcomeOk, Diff: diff})
	})
}

func (app *Service) UnlinkProfileDatabase(ctx context.Context, id int64, moveInUse bool) (pcdstore.PcdUnlinkResult, error) {
	var result pcdstore.PcdUnlinkResult
	err := app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		var err error
		if result, err = app.repo.UnlinkPcdDatabaseTx(ctx, tx, id, moveInUse); err != nil {
			return err
		}
		moved := make([]map[string]any, len(result.Moved))
		for i, m := range result.Moved {
			moved[i] = map[string]any{"from": m.From, "to": m.To, "name": m.Name}
		}
		return audit.Record(identity.AuditRecord{Action: ProfileDatabaseTarget + ".unlinked", TargetType: ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: result.Name, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"moved": moved}})
	})

	return result, err
}
