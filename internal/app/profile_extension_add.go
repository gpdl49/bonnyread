package app

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

// Adding the extension schema dependency to a git database (07-profiles
// PRF-068). The request checks what it can at once and queues a job that
// commits only the rewritten pcd.json, pushes it to the branch and pulls it.
// As a publish, an ambiguous push is never replayed (D28).

func checkExtensionTarget(row *ent.PcdDatabase) error {
	err := profiles.CheckExtensionTarget(row)
	switch err {
	case profiles.ErrExtensionUnsupported:
		return problem(http.StatusConflict, "profile_database_unsupported", err.Error())
	case profiles.ErrExtensionToken:
		return problem(http.StatusUnprocessableEntity, "token_required", err.Error())
	case profiles.ErrExtensionDeclared:
		return problem(http.StatusConflict, "extension_already_declared", err.Error())
	}
	return err
}

func (app *App) AddProfileDatabaseExtension(ctx context.Context, id int64, input gen.ProfileExtensionInput) (gen.ProfileDatabase, error) {
	if !valueOf(input.Acknowledge) {
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "acknowledgement_required", profiles.ProfileExtensionWarning)
	}
	spec := pcd.PublishExtensionSpec
	if input.Version != nil {
		spec = strings.TrimSpace(*input.Version)
	}
	if err := pcd.CheckExtensionSpec(spec); err != nil {
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "invalid_extension_version", err.Error())
	}
	row, err := app.store.Catalog.PcdDatabase.Get(ctx, id)
	if err != nil {
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	}
	if err := checkExtensionTarget(row); err != nil {
		return gen.ProfileDatabase{}, err
	}
	remoteCtx, cancel := context.WithTimeout(ctx, profiles.RemoteTimeout)
	defer cancel()
	if _, err := pcd.ResolveDependency(remoteCtx, pcd.Dependency{URL: pcd.ExtensionSchemaURL, FetchURL: pcdExtensionURL, Spec: spec},
		profiles.PcdRemote(row).Token); err != nil {
		return gen.ProfileDatabase{}, problem(http.StatusUnprocessableEntity, "extension_unavailable",
			"The extension schema "+spec+" could not be resolved: "+profiles.SafeGitError(err))
	}
	args := profiles.ExtensionArgs{DatabaseID: id, Version: spec, ActorID: httpapi.RequestMetaFrom(ctx).Principal.UserID}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.PcdDatabase.Get(ctx, id)
		if err != nil {
			return err
		}
		if err := checkExtensionTarget(row); err != nil {
			return err
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, &river.InsertOpts{MaxAttempts: 1, UniqueOpts: profiles.SyncUnique()}); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: profiles.ProfileDatabaseTarget + ".extension_queued", TargetType: profiles.ProfileDatabaseTarget,
			TargetID: fmt.Sprint(id), TargetName: row.Name, Outcome: auditevent.OutcomeOk,
			Diff: map[string]any{"version": spec}})
	})
	if err != nil {
		return gen.ProfileDatabase{}, profileDatabaseProblem(err)
	}
	return app.GetProfileDatabase(ctx, id)
}
