package app

import (
	"context"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"

	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

func (app *App) GetMyRequestQuota(ctx context.Context) (gen.RequestQuotas, error) {
	p := httpapi.RequestMetaFrom(ctx).Principal
	return app.readRequestQuota(ctx, p, p.UserID, false)
}

func (app *App) GetUserRequestQuota(ctx context.Context, subjectID string) (gen.RequestQuotas, error) {
	return app.readRequestQuota(ctx, httpapi.RequestMetaFrom(ctx).Principal, subjectID, true)
}

func (app *App) readRequestQuota(ctx context.Context, actor access.Principal, subjectID string, named bool) (gen.RequestQuotas, error) {
	kinds, err := httpapi.RequestQuotaReadKinds(actor, subjectID, named)
	if err != nil {
		op := "getMyRequestQuota"
		if named {
			op = "getUserRequestQuota"
		}
		return nil, requestapi.RecordDenied(ctx, app.AuditDenied, op, err)
	}
	out := gen.RequestQuotas{}
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		u, err := tx.Catalog.User.Get(ctx, subjectID)
		if ent.IsNotFound(err) {
			return problem(404, "not_found", "User not found.")
		}
		if err != nil {
			return err
		}
		rows, err := identity.LoadAssignments(ctx, tx.Catalog, subjectID)
		if err != nil {
			return err
		}
		assignments, grants := access.ScopedAssignments(u, rows)
		// IAM-084 reports the account's quota. The inspecting credential
		// authorizes the read; its cap is not a role assignment of the subject.
		subject := access.Principal{UserID: u.ID, Assignments: assignments, Grants: grants}
		now := app.clock().UTC()
		for _, k := range kinds {
			if len(httpapi.RequestCreateRoles(subject, k)) == 0 {
				continue
			}
			kind := slotdefinition.MediaKind(k)
			quota, err := requestQuota(ctx, tx, subject, kind)
			if err != nil {
				return err
			}
			usage, err := repo.UserRequestQuota(ctx, tx, subjectID, kind, quota, now)
			if err != nil {
				return err
			}
			out[k] = gen.KindQuota{Days: usage.Days, Used: usage.Used, Limit: quotaNullable(usage.Limit), Remaining: quotaNullable(usage.Remaining), ResetsAt: quotaNullable(usage.ResetsAt)}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func quotaNullable[T any](v *T) nullable.Nullable[T] {
	if v == nil {
		return nullable.NewNullNullable[T]()
	}
	return nullable.NewNullableWithValue(*v)
}
