package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/egressproxy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/solver"
)

var _ httpapi.OutboundSettingsBackend = (*App)(nil)

func applyOutboundID(target **string, value nullable.Nullable[uuid.UUID]) {
	if value.IsSpecified() {
		*target = nil
		if id, err := value.Get(); err == nil {
			s := id.String()
			*target = &s
		}
	}
}

func outboundID(id *string) nullable.Nullable[uuid.UUID] {
	if id == nil {
		return nil
	}
	return nullable.NewNullableWithValue(uuid.MustParse(*id))
}

func outboundSettingsChange(audit *identity.AuditSink, resource, action, id string) error {
	return audit.Record(identity.AuditRecord{Action: resource + "." + action, Outcome: auditevent.OutcomeOk, TargetType: resource, TargetID: id})
}

func checkOutboundVersion(tag string, version int) error {
	if tag != httpapi.NamingETag(version) {
		return problem(412, "precondition_failed", "The outbound settings changed. Reload and try again.")
	}
	return nil
}

func outboundProblem(err error) error {
	var invalid settings.ValidationError
	switch {
	case errors.As(err, &invalid):
		return problem(422, "validation_failed", invalid.Detail)
	case errors.Is(err, settings.ErrProxyInUse), errors.Is(err, settings.ErrSolverInUse), errors.Is(err, settings.ErrDuplicateName):
		return problem(409, "conflict", err.Error())
	}
	return err
}

func proxyKinds[To, From ~string](kinds []From) []To {
	result := make([]To, len(kinds))
	for i, kind := range kinds {
		result[i] = To(kind)
	}
	return result
}

func proxyResource(row *ent.EgressProxy) gen.OutboundProxy {
	return gen.OutboundProxy{
		Id: uuid.MustParse(row.ID), Name: row.Name, Kind: gen.OutboundProxyKind(row.Kind), Url: row.URL,
		IsDefault: row.IsDefault, DefaultKinds: proxyKinds[gen.OutboundRequestKind](row.DefaultKinds), Version: row.Version, CredentialsSet: row.Username != "" || row.Password != "",
	}
}

func (app *App) ListOutboundProxies(ctx context.Context) ([]gen.OutboundProxy, error) {
	rows, err := app.outbound.ListProxies(ctx)
	result := make([]gen.OutboundProxy, 0, len(rows))
	for _, row := range rows {
		result = append(result, proxyResource(row))
	}
	return result, err
}

func (app *App) CreateOutboundProxy(ctx context.Context, input gen.OutboundProxyCreate) (out gen.OutboundProxy, err error) {
	row := &ent.EgressProxy{ID: uuid.NewString(), Name: input.Name, Kind: egressproxy.Kind(input.Kind), URL: input.Url,
		IsDefault: valueOr(input.IsDefault, false)}
	if input.DefaultKinds != nil {
		row.DefaultKinds = proxyKinds[string](*input.DefaultKinds)
	}
	row.Username, _ = input.Username.Get()
	row.Password, _ = input.Password.Get()
	if err := settings.ValidateProxy(row); err != nil {
		return out, outboundProblem(err)
	}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		saved, err := settings.CreateProxy(ctx, tx, row)
		if err != nil {
			return outboundProblem(err)
		}
		out = proxyResource(saved)
		return outboundSettingsChange(audit, "egress_proxy", "created", row.ID)
	})
	return out, err
}

func (app *App) UpdateOutboundProxy(ctx context.Context, id, tag string, input gen.OutboundProxyUpdate) (out gen.OutboundProxy, err error) {
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.EgressProxy.Get(ctx, id)
		if err != nil {
			return notFound(err, "Proxy not found.")
		}
		if err := checkOutboundVersion(tag, row.Version); err != nil {
			return err
		}
		row.Name = valueOr(input.Name, row.Name)
		row.Kind = egressproxy.Kind(valueOr(input.Kind, gen.OutboundProxyKind(row.Kind)))
		row.URL = valueOr(input.Url, row.URL)
		row.IsDefault = valueOr(input.IsDefault, row.IsDefault)
		if input.DefaultKinds != nil {
			row.DefaultKinds = proxyKinds[string](*input.DefaultKinds)
		}
		if input.Username.IsSpecified() {
			row.Username, _ = input.Username.Get()
		}
		if input.Password.IsSpecified() {
			row.Password, _ = input.Password.Get()
		}
		if err := settings.ValidateProxy(row); err != nil {
			return outboundProblem(err)
		}
		saved, err := settings.UpdateProxy(ctx, tx, row)
		if err != nil {
			return outboundProblem(err)
		}
		out = proxyResource(saved)
		return outboundSettingsChange(audit, "egress_proxy", "updated", id)
	})
	return out, err
}

func (app *App) DeleteOutboundProxy(ctx context.Context, id, tag string) error {
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.EgressProxy.Get(ctx, id)
		if err != nil {
			return notFound(err, "Proxy not found.")
		}
		if err := checkOutboundVersion(tag, row.Version); err != nil {
			return err
		}
		if err := settings.DeleteProxy(ctx, tx, id); err != nil {
			return outboundProblem(err)
		}
		return outboundSettingsChange(audit, "egress_proxy", "deleted", id)
	})
}

func solverResource(row *ent.Solver) gen.OutboundSolver {
	return gen.OutboundSolver{
		Id: uuid.MustParse(row.ID), Name: row.Name, Kind: gen.OutboundSolverKind(row.Kind), Url: row.URL,
		MaxSessions: row.MaxSessions, TimeoutSeconds: row.TimeoutSeconds, Version: row.Version,
	}
}

func (app *App) ListOutboundSolvers(ctx context.Context) ([]gen.OutboundSolver, error) {
	rows, err := app.outbound.ListSolvers(ctx)
	result := make([]gen.OutboundSolver, 0, len(rows))
	for _, row := range rows {
		result = append(result, solverResource(row))
	}
	return result, err
}

func (app *App) CreateOutboundSolver(ctx context.Context, input gen.OutboundSolverCreate) (out gen.OutboundSolver, err error) {
	row := &ent.Solver{ID: uuid.NewString(), Name: input.Name, Kind: solver.Kind(input.Kind), URL: input.Url,
		MaxSessions: valueOr(input.MaxSessions, 2), TimeoutSeconds: valueOr(input.TimeoutSeconds, 30)}
	if err := settings.ValidateSolver(row); err != nil {
		return out, outboundProblem(err)
	}
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		saved, err := settings.CreateSolver(ctx, tx, row)
		if err != nil {
			return outboundProblem(err)
		}
		out = solverResource(saved)
		return outboundSettingsChange(audit, "solver", "created", row.ID)
	})
	return out, err
}

func (app *App) UpdateOutboundSolver(ctx context.Context, id, tag string, input gen.OutboundSolverUpdate) (out gen.OutboundSolver, err error) {
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.Solver.Get(ctx, id)
		if err != nil {
			return notFound(err, "Solver not found.")
		}
		if err := checkOutboundVersion(tag, row.Version); err != nil {
			return err
		}
		row.Name = valueOr(input.Name, row.Name)
		row.Kind = solver.Kind(valueOr(input.Kind, gen.OutboundSolverKind(row.Kind)))
		row.URL = valueOr(input.Url, row.URL)
		row.MaxSessions = valueOr(input.MaxSessions, row.MaxSessions)
		row.TimeoutSeconds = valueOr(input.TimeoutSeconds, row.TimeoutSeconds)
		if err := settings.ValidateSolver(row); err != nil {
			return outboundProblem(err)
		}
		saved, err := settings.UpdateSolver(ctx, row)
		if err != nil {
			return outboundProblem(err)
		}
		out = solverResource(saved)
		return outboundSettingsChange(audit, "solver", "updated", id)
	})
	return out, err
}

func (app *App) DeleteOutboundSolver(ctx context.Context, id, tag string) error {
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := tx.Catalog.Solver.Get(ctx, id)
		if err != nil {
			return notFound(err, "Solver not found.")
		}
		if err := checkOutboundVersion(tag, row.Version); err != nil {
			return err
		}
		if err := settings.DeleteSolver(ctx, tx, id); err != nil {
			return outboundProblem(err)
		}
		return outboundSettingsChange(audit, "solver", "deleted", id)
	})
}

func indexerAssignment(row *ent.Indexer) gen.OutboundIndexerAssignment {
	return gen.OutboundIndexerAssignment{
		Version: row.Version, ProxyId: outboundID(row.ProxyID), SolverId: outboundID(row.SolverID),
	}
}

func (app *App) GetIndexerOutboundAssignment(ctx context.Context, id string) (gen.OutboundIndexerAssignment, error) {
	row, err := managed.ReadIndexer(ctx, app.store.Catalog, id)
	if err != nil {
		return gen.OutboundIndexerAssignment{}, httpapi.ManagedProblem(err)
	}
	return indexerAssignment(row), nil
}

func (app *App) UpdateIndexerOutboundAssignment(ctx context.Context, id, tag string, input gen.OutboundIndexerAssignmentUpdate) (gen.OutboundIndexerAssignment, error) {
	row, err := app.managed.AssignOutbound(ctx, id, tag, func(row *ent.Indexer) {
		applyOutboundID(&row.ProxyID, input.ProxyId)
		applyOutboundID(&row.SolverID, input.SolverId)
	})
	if row == nil {
		return gen.OutboundIndexerAssignment{}, outboundProblem(httpapi.ManagedProblem(err))
	}
	return indexerAssignment(row), outboundProblem(httpapi.ManagedProblem(err))
}

func notificationAssignment(row *ent.NotificationTarget) gen.OutboundNotificationAssignment {
	return gen.OutboundNotificationAssignment{Version: row.Version, ProxyId: outboundID(row.ProxyID)}
}

func (app *App) GetNotificationOutboundAssignment(ctx context.Context, id string) (gen.OutboundNotificationAssignment, error) {
	row, err := readNotificationTarget(ctx, app.store.Catalog, id)
	if err != nil {
		return gen.OutboundNotificationAssignment{}, err
	}
	return notificationAssignment(row), nil
}

func (app *App) UpdateNotificationOutboundAssignment(ctx context.Context, id, tag string, input gen.OutboundNotificationAssignmentUpdate) (out gen.OutboundNotificationAssignment, err error) {
	unlock, err := app.notifications.LockTarget(ctx, id)
	if err != nil {
		return out, err
	}
	defer unlock()
	err = app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := readNotificationTarget(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if row.Impl == notificationtarget.ImplScript {
			return problem(422, "validation_failed", "Only HTTP notification connections can use an outbound proxy.")
		}
		if err := checkOutboundVersion(tag, row.Version); err != nil {
			return err
		}
		applyOutboundID(&row.ProxyID, input.ProxyId)
		saved, err := app.notifications.AssignProxy(ctx, tx, row)
		if err != nil {
			return outboundProblem(err)
		}
		out = notificationAssignment(saved)
		return notificationChange(ctx, tx, audit, id, "outbound_assigned")
	})
	return out, err
}
