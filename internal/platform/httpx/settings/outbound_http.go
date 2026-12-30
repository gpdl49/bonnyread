package settings

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/egressproxy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/solver"
)

type Service struct {
	db   *store.Store
	node string
}

func New(db *store.Store, node string) *Service {
	return &Service{db: db, node: node}
}

func (service *Service) Resolve(ctx context.Context, kind RequestKind, proxyID, solverID *string) (*httpx.Proxy, *httpx.Solver, string, error) {
	proxy, egress, err := Proxy(ctx, service.db.Catalog, kind, proxyID)
	if err != nil || solverID == nil {
		return proxy, nil, egress, err
	}
	row, err := service.db.Catalog.Solver.Get(ctx, *solverID)
	if err != nil {
		return nil, nil, "", err
	}
	solver, err := httpx.NewSolver(Solver(row), proxy, egress, ClearanceStore{DB: service.db.State.DB, Node: service.node})
	return proxy, solver, egress, err
}

type ValidationError struct{ Detail string }

func (err ValidationError) Error() string { return err.Detail }

var (
	ErrProxyInUse    = errors.New("Remove the proxy from indexers and notification targets before deleting it.")
	ErrDuplicateName = errors.New("That name is already used by another outbound connection.")
	ErrSolverInUse   = errors.New("Remove the solver from indexers before deleting it.")
)

func CheckRefs(ctx context.Context, catalog *ent.Client, proxyID, solverID *string) error {
	if proxyID != nil {
		exists, err := catalog.EgressProxy.Query().Where(egressproxy.IDEQ(*proxyID)).Exist(ctx)
		if err != nil {
			return err
		}
		if !exists {
			return ValidationError{Detail: "Choose an existing proxy."}
		}
	}
	if solverID != nil {
		exists, err := catalog.Solver.Query().Where(solver.IDEQ(*solverID)).Exist(ctx)
		if err != nil {
			return err
		}
		if !exists {
			return ValidationError{Detail: "Choose an existing solver."}
		}
	}
	return nil
}

func ValidateProxy(row *ent.EgressProxy) error {
	row.Name = strings.TrimSpace(row.Name)
	if row.Name == "" {
		return ValidationError{Detail: "Enter a proxy name."}
	}
	seen := make([]string, 0, len(row.DefaultKinds))
	for _, name := range row.DefaultKinds {
		switch (RequestKind{name}) {
		case Trackers(), DownloadClients(), Metadata(), SignIn(), Notifications(), Feeds():
		default:
			return ValidationError{Detail: "Choose supported request kinds for the default proxy."}
		}
		if slices.Contains(seen, name) {
			return ValidationError{Detail: "Choose each request kind only once."}
		}
		seen = append(seen, name)
	}
	proxy := httpx.Proxy{Kind: string(row.Kind), URL: row.URL, Username: row.Username, Password: row.Password}
	if err := proxy.Validate(); err != nil {
		return ValidationError{Detail: err.Error()}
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

func ValidateSolver(row *ent.Solver) error {
	row.Name = strings.TrimSpace(row.Name)
	if row.Name == "" {
		return ValidationError{Detail: "Enter a solver name."}
	}
	if err := Solver(row).Validate(); err != nil {
		return ValidationError{Detail: err.Error()}
	}
	return nil
}

func (service *Service) ListProxies(ctx context.Context) ([]*ent.EgressProxy, error) {
	return service.db.Catalog.EgressProxy.Query().Order(ent.Asc(egressproxy.FieldName)).All(ctx)
}

func CreateProxy(ctx context.Context, tx *store.Tx, row *ent.EgressProxy) (*ent.EgressProxy, error) {
	if err := unsetOtherDefaultProxy(ctx, tx.Catalog, row.ID, row.IsDefault); err != nil {
		return nil, err
	}
	create := tx.Catalog.EgressProxy.Create().SetID(row.ID).SetName(row.Name).SetKind(row.Kind).
		SetURL(row.URL).SetIsDefault(row.IsDefault).SetUsername(row.Username).SetPassword(row.Password)
	if row.DefaultKinds != nil {
		create.SetDefaultKinds(row.DefaultKinds)
	}
	saved, err := create.Save(ctx)
	return saved, saveError(err)
}

func UpdateProxy(ctx context.Context, tx *store.Tx, row *ent.EgressProxy) (*ent.EgressProxy, error) {
	if err := unsetOtherDefaultProxy(ctx, tx.Catalog, row.ID, row.IsDefault); err != nil {
		return nil, err
	}
	saved, err := row.Update().SetName(row.Name).SetKind(row.Kind).SetURL(row.URL).SetIsDefault(row.IsDefault).
		SetUsername(row.Username).SetPassword(row.Password).SetDefaultKinds(row.DefaultKinds).AddVersion(1).Save(ctx)
	return saved, saveError(err)
}

func DeleteProxy(ctx context.Context, tx *store.Tx, id string) error {
	indexers, err := tx.Catalog.Indexer.Query().Where(indexer.ProxyIDEQ(id)).Exist(ctx)
	if err != nil {
		return err
	}
	targets, err := tx.Catalog.NotificationTarget.Query().Where(notificationtarget.ProxyIDEQ(id)).Exist(ctx)
	if err != nil {
		return err
	}
	if indexers || targets {
		return ErrProxyInUse
	}
	return tx.Catalog.EgressProxy.DeleteOneID(id).Exec(ctx)
}

func (service *Service) ListSolvers(ctx context.Context) ([]*ent.Solver, error) {
	return service.db.Catalog.Solver.Query().Order(ent.Asc(solver.FieldName)).All(ctx)
}

func CreateSolver(ctx context.Context, tx *store.Tx, row *ent.Solver) (*ent.Solver, error) {
	saved, err := tx.Catalog.Solver.Create().SetID(row.ID).SetName(row.Name).SetKind(row.Kind).SetURL(row.URL).
		SetMaxSessions(row.MaxSessions).SetTimeoutSeconds(row.TimeoutSeconds).Save(ctx)
	return saved, saveError(err)
}

func UpdateSolver(ctx context.Context, row *ent.Solver) (*ent.Solver, error) {
	saved, err := row.Update().SetName(row.Name).SetKind(row.Kind).SetURL(row.URL).
		SetMaxSessions(row.MaxSessions).SetTimeoutSeconds(row.TimeoutSeconds).AddVersion(1).Save(ctx)
	return saved, saveError(err)
}

func DeleteSolver(ctx context.Context, tx *store.Tx, id string) error {
	used, err := tx.Catalog.Indexer.Query().Where(indexer.SolverIDEQ(id)).Exist(ctx)
	if err != nil {
		return err
	}
	if used {
		return ErrSolverInUse
	}
	return tx.Catalog.Solver.DeleteOneID(id).Exec(ctx)
}

func saveError(err error) error {
	if ent.IsConstraintError(err) {
		return ErrDuplicateName
	}
	return err
}
