package profiles

import (
	"context"
	"fmt"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/riverqueue/river"
)

func (app *Service) QueueExtension(ctx context.Context, id int64, spec, actor string) error {
	row, err := app.store.Catalog.PcdDatabase.Get(ctx, id)
	if err != nil {
		return err
	}
	if err := CheckExtensionTarget(row); err != nil {
		return err
	}
	remoteCtx, cancel := context.WithTimeout(ctx, RemoteTimeout)
	defer cancel()
	if _, err := pcd.ResolveDependency(remoteCtx, pcd.Dependency{URL: pcd.ExtensionSchemaURL, FetchURL: app.extensionURL(), Spec: spec},
		PcdRemote(row).Token); err != nil {
		return profileError("extension_unavailable",
			"The extension schema "+spec+" could not be resolved: "+SafeGitError(err))
	}
	args := ExtensionArgs{DatabaseID: id, Version: spec, ActorID: actor}
	err = app.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.PcdDatabase.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := CheckExtensionTarget(row); err != nil {
			return err
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{MaxAttempts: 1, UniqueOpts: SyncUnique()}); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: ProfileDatabaseTarget + ".extension_queued", TargetType: ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: row.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"version": spec}})
	})
	return err
}
