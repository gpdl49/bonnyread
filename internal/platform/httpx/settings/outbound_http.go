package app

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/egressproxy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/solver"
)

var _ httpapi.OutboundSettingsBackend = (*App)(nil)

func (app *App) outboundIndexer(ctx context.Context, row *ent.Indexer, purpose string) (indexerDriver, error) {
	proxy, egress, err := settings.Proxy(ctx, app.store.Catalog, row.ProxyID)
	if err != nil {
		return nil, err
	}
	var challengeSolver *httpx.Solver
	if row.SolverID != nil {
		config, err := app.store.Catalog.Solver.Get(ctx, *row.SolverID)
		if err != nil {
			return nil, err
		}
		challengeSolver, err = httpx.NewSolver(settings.Solver(config), proxy, egress, settings.ClearanceStore{DB: app.store.State.DB, Node: app.nodeID})
		if err != nil {
			return nil, err
		}
	}
	beforeReplay := func(ctx context.Context) error { return app.awaitIndexerSlot(ctx, row, purpose) }
	if row.Driver == indexer.DriverCardigann {
		return app.cardigannIndexer(ctx, row, proxy, challengeSolver, beforeReplay)
	}
	if row.Driver == indexer.DriverNative {
		return app.nativeIndexer(row, proxy, challengeSolver, beforeReplay)
	}
	if row.Driver == indexer.DriverRss {
		return newRSSIndexer(row, proxy, challengeSolver, beforeReplay)
	}
	return acquisition.NewIndexerWithEgress(row.BaseURL, row.APIKey, proxy, challengeSolver, beforeReplay)
}

func (app *App) closeOutboundHTTP() {
	if app.acquisition != nil {
		app.acquisition.CloseIdleConnections()
	}
	if app.tvdb != nil {
		app.tvdb.CloseIdleConnections()
	}
	if app.tmdb != nil {
		app.tmdb.CloseIdleConnections()
	}
}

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

func checkOutboundRefs(ctx context.Context, catalog *ent.Client, proxyID, solverID *string) error {
	if proxyID != nil {
		exists, err := catalog.EgressProxy.Query().Where(egressproxy.IDEQ(*proxyID)).Exist(ctx)
		if err != nil {
			return err
		}
		if !exists {
			return problem(422, "validation_failed", "Choose an existing proxy.")
		}
	}
	if solverID != nil {
		exists, err := catalog.Solver.Query().Where(solver.IDEQ(*solverID)).Exist(ctx)
		if err != nil {
			return err
		}
		if !exists {
			return problem(422, "validation_failed", "Choose an existing solver.")
		}
	}
	return nil
}

func outboundSettingsChange(audit *auditLog, resource, action, id string) error {
	return audit.record(auditRecord{action: resource + "." + action, outcome: auditevent.OutcomeOk, targetType: resource, targetID: id})
}

func checkOutboundVersion(tag string, version int) error {
	if tag != httpapi.NamingETag(version) {
		return problem(412, "precondition_failed", "The outbound settings changed. Reload and try again.")
	}
	return nil
}

func outboundConstraint(err error) error {
	if ent.IsConstraintError(err) {
		return problem(409, "conflict", "That name is already used by another outbound connection.")
	}
	return err
}

func proxyResource(row *ent.EgressProxy) gen.OutboundProxy {
	return gen.OutboundProxy{
		Id: uuid.MustParse(row.ID), Name: row.Name, Kind: gen.OutboundProxyKind(row.Kind), Url: row.URL,
		IsDefault: row.IsDefault, Version: row.Version, CredentialsSet: row.Username != "" || row.Password != "",
	}
}

func (app *App) ListOutboundProxies(ctx context.Context) ([]gen.OutboundProxy, error) {
	rows, err := app.store.Catalog.EgressProxy.Query().Order(ent.Asc(egressproxy.FieldName)).All(ctx)
	result := make([]gen.OutboundProxy, 0, len(rows))
	for _, row := range rows {
		result = append(result, proxyResource(row))
	}
	return result, err
}

func validateProxy(row *ent.EgressProxy) error {
	row.Name = strings.TrimSpace(row.Name)
	if row.Name == "" {
		return problem(422, "validation_failed", "Enter a proxy name.")
	}
	proxy := httpx.Proxy{Kind: string(row.Kind), URL: row.URL, Username: row.Username, Password: row.Password}
	if err := proxy.Validate(); err != nil {
		return problem(422, "validation_failed", err.Error())
	}
	return nil
}

func unsetOtherDefaultProxy(ctx context.Context, catalog *ent.Client, id string, setDefault bool) error {
	if !setDefault {
		return nil
	}
	return catalog.EgressProxy.Update().Where(egressproxy.IDNEQ(id), egressproxy.IsDefaultEQ(true)).
		SetIsDefault(false).AddVersion(1).Exec(ctx)
}

func (app *App) CreateOutboundProxy(ctx context.Context, input gen.OutboundProxyCreate) (out gen.OutboundProxy, err error) {
	row := &ent.EgressProxy{ID: uuid.NewString(), Name: input.Name, Kind: egressproxy.Kind(input.Kind), URL: input.Url,
		IsDefault: valueOr(input.IsDefault, false)}
	row.Username, _ = input.Username.Get()
	row.Password, _ = input.Password.Get()
	if err := validateProxy(row); err != nil {
		return out, err
	}
	err = app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		if err := unsetOtherDefaultProxy(ctx, tx.Catalog, row.ID, row.IsDefault); err != nil {
			return err
		}
		saved, err := tx.Catalog.EgressProxy.Create().SetID(row.ID).SetName(row.Name).SetKind(row.Kind).
			SetURL(row.URL).SetIsDefault(row.IsDefault).SetUsername(row.Username).SetPassword(row.Password).Save(ctx)
		if err != nil {
			return outboundConstraint(err)
		}
		out = proxyResource(saved)
		return outboundSettingsChange(audit, "egress_proxy", "created", row.ID)
	})
	return out, err
}

func (app *App) UpdateOutboundProxy(ctx context.Context, id, tag string, input gen.OutboundProxyUpdate) (out gen.OutboundProxy, err error) {
	err = app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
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
		if input.Username.IsSpecified() {
			row.Username, _ = input.Username.Get()
		}
		if input.Password.IsSpecified() {
			row.Password, _ = input.Password.Get()
		}
		if err := validateProxy(row); err != nil {
			return err
		}
		if err := unsetOtherDefaultProxy(ctx, tx.Catalog, id, row.IsDefault); err != nil {
			return err
		}
		saved, err := row.Update().SetName(row.Name).SetKind(row.Kind).SetURL(row.URL).SetIsDefault(row.IsDefault).
			SetUsername(row.Username).SetPassword(row.Password).AddVersion(1).Save(ctx)
		if err != nil {
			return outboundConstraint(err)
		}
		out = proxyResource(saved)
		return outboundSettingsChange(audit, "egress_proxy", "updated", id)
	})
	return out, err
}

func (app *App) DeleteOutboundProxy(ctx context.Context, id, tag string) error {
	return app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		row, err := tx.Catalog.EgressProxy.Get(ctx, id)
		if err != nil {
			return notFound(err, "Proxy not found.")
		}
		if err := checkOutboundVersion(tag, row.Version); err != nil {
			return err
		}
		indexers, err := tx.Catalog.Indexer.Query().Where(indexer.ProxyIDEQ(id)).Exist(ctx)
		if err != nil {
			return err
		}
		targets, err := tx.Catalog.NotificationTarget.Query().Where(notificationtarget.ProxyIDEQ(id)).Exist(ctx)
		if err != nil {
			return err
		}
		if indexers || targets {
			return problem(409, "conflict", "Remove the proxy from indexers and notification targets before deleting it.")
		}
		if err := tx.Catalog.EgressProxy.DeleteOneID(id).Exec(ctx); err != nil {
			return err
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
	rows, err := app.store.Catalog.Solver.Query().Order(ent.Asc(solver.FieldName)).All(ctx)
	result := make([]gen.OutboundSolver, 0, len(rows))
	for _, row := range rows {
		result = append(result, solverResource(row))
	}
	return result, err
}

func validateSolver(row *ent.Solver) error {
	row.Name = strings.TrimSpace(row.Name)
	if row.Name == "" {
		return problem(422, "validation_failed", "Enter a solver name.")
	}
	if err := settings.Solver(row).Validate(); err != nil {
		return problem(422, "validation_failed", err.Error())
	}
	return nil
}

func (app *App) CreateOutboundSolver(ctx context.Context, input gen.OutboundSolverCreate) (out gen.OutboundSolver, err error) {
	row := &ent.Solver{ID: uuid.NewString(), Name: input.Name, Kind: solver.Kind(input.Kind), URL: input.Url,
		MaxSessions: valueOr(input.MaxSessions, 2), TimeoutSeconds: valueOr(input.TimeoutSeconds, 30)}
	if err := validateSolver(row); err != nil {
		return out, err
	}
	err = app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		saved, err := tx.Catalog.Solver.Create().SetID(row.ID).SetName(row.Name).SetKind(row.Kind).SetURL(row.URL).
			SetMaxSessions(row.MaxSessions).SetTimeoutSeconds(row.TimeoutSeconds).Save(ctx)
		if err != nil {
			return outboundConstraint(err)
		}
		out = solverResource(saved)
		return outboundSettingsChange(audit, "solver", "created", row.ID)
	})
	return out, err
}

func (app *App) UpdateOutboundSolver(ctx context.Context, id, tag string, input gen.OutboundSolverUpdate) (out gen.OutboundSolver, err error) {
	err = app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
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
		if err := validateSolver(row); err != nil {
			return err
		}
		saved, err := row.Update().SetName(row.Name).SetKind(row.Kind).SetURL(row.URL).
			SetMaxSessions(row.MaxSessions).SetTimeoutSeconds(row.TimeoutSeconds).AddVersion(1).Save(ctx)
		if err != nil {
			return outboundConstraint(err)
		}
		out = solverResource(saved)
		return outboundSettingsChange(audit, "solver", "updated", id)
	})
	return out, err
}

func (app *App) DeleteOutboundSolver(ctx context.Context, id, tag string) error {
	return app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		row, err := tx.Catalog.Solver.Get(ctx, id)
		if err != nil {
			return notFound(err, "Solver not found.")
		}
		if err := checkOutboundVersion(tag, row.Version); err != nil {
			return err
		}
		used, err := tx.Catalog.Indexer.Query().Where(indexer.SolverIDEQ(id)).Exist(ctx)
		if err != nil {
			return err
		}
		if used {
			return problem(409, "conflict", "Remove the solver from indexers before deleting it.")
		}
		if err := tx.Catalog.Solver.DeleteOneID(id).Exec(ctx); err != nil {
			return err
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
	row, err := readIndexer(ctx, app.store.Catalog, id)
	if err != nil {
		return gen.OutboundIndexerAssignment{}, err
	}
	return indexerAssignment(row), nil
}

func (app *App) UpdateIndexerOutboundAssignment(ctx context.Context, id, tag string, input gen.OutboundIndexerAssignmentUpdate) (out gen.OutboundIndexerAssignment, err error) {
	err = app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		row, err := readIndexer(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := checkOutboundVersion(tag, row.Version); err != nil {
			return err
		}
		applyOutboundID(&row.ProxyID, input.ProxyId)
		applyOutboundID(&row.SolverID, input.SolverId)
		if err := checkOutboundRefs(ctx, tx.Catalog, row.ProxyID, row.SolverID); err != nil {
			return err
		}
		update := row.Update().AddVersion(1)
		if row.ProxyID == nil {
			update.ClearProxyID()
		}
		if row.SolverID == nil {
			update.ClearSolverID()
		}
		saved, err := update.SetNillableProxyID(row.ProxyID).SetNillableSolverID(row.SolverID).Save(ctx)
		if err != nil {
			return err
		}
		if err := row.Edges.State.Update().ClearCaps().ClearCapsFetchedAt().
			SetFacets(map[string]acquisition.FacetState{}).Exec(ctx); err != nil {
			return err
		}
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, indexerCapsArgs{ID: id, Version: saved.Version}, nil); err != nil {
			return err
		}
		out = indexerAssignment(saved)
		return publishIndexerChange(ctx, tx, audit, id, "outbound_assigned")
	})
	return out, err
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
	err = app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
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
		if err := checkOutboundRefs(ctx, tx.Catalog, row.ProxyID, nil); err != nil {
			return err
		}
		update := row.Update().AddVersion(1).SetFailures(0).ClearDisabledUntil().SetLastError("")
		if row.ProxyID == nil {
			update.ClearProxyID()
		}
		saved, err := update.SetNillableProxyID(row.ProxyID).Save(ctx)
		if err != nil {
			return err
		}
		if err := app.notifications.ClearIssue(ctx, tx, id); err != nil {
			return err
		}
		out = notificationAssignment(saved)
		return notificationChange(ctx, tx, audit, id, "outbound_assigned")
	})
	return out, err
}
