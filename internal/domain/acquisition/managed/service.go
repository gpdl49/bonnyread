package managed

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"

	"context"
	"net/url"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type Service struct {
	store             *store.Store
	clock             func() time.Time
	auditTransact     identity.AuditTransaction
	schedules         func() *schedule.Scheduler
	resolveOutbound   func(context.Context, settings.RequestKind, *string, *string) (*httpx.Proxy, *httpx.Solver, string, error)
	torrentConfigured func(context.Context, *ent.Client) (bool, error)
	irc               *ircService
	ircNodeID         string
	limits            indexerLimiter
	queryMemo         indexerQueryMemo
	catalogue         definitionCatalogue
	legacy            *acquisition.Client
	drivers           map[indexer.Driver]driverFactory
	driverError       error
	budgetOverride    BudgetFunc
	backlogCandidates BacklogCandidates
	backlogChanged    BacklogChange
	dispatchRoutes    []DispatchRoute
}

func New(db *store.Store, clock func() time.Time, audit identity.AuditTransaction,
	schedules func() *schedule.Scheduler,
	resolveOutbound func(context.Context, settings.RequestKind, *string, *string) (*httpx.Proxy, *httpx.Solver, string, error),
	torrentConfigured func(context.Context, *ent.Client) (bool, error),
) *Service {
	service := &Service{
		store: db, clock: clock, auditTransact: audit, schedules: schedules,
		resolveOutbound: resolveOutbound, torrentConfigured: torrentConfigured,
	}
	service.drivers, service.driverError = service.registerDrivers()
	return service
}

func (s *Service) ConfigureLegacyIndexer(origin, key string) error {
	client, err := acquisition.NewWithEgress(origin, key,
		settings.DefaultProxy(s.store.Catalog, settings.Trackers()),
		settings.DefaultProxy(s.store.Catalog, settings.Metadata()))
	s.legacy = client
	return err
}

func (s *Service) LegacyIndexer() *acquisition.Client { return s.legacy }

func (s *Service) CloseIdleConnections() {
	if s.legacy != nil {
		s.legacy.CloseIdleConnections()
	}
}

func (s *Service) QueryMemo(ctx context.Context, row *ent.Indexer, query url.Values, offset, limit int, now time.Time, fetch func() (acquisition.Page, error)) (acquisition.Page, error) {
	return s.queryMemo.do(ctx, indexerQueryKey(row, query, offset, limit), now, fetch)
}

// ResetQueryMemoForTest clears the memo between test phases with no active queries.
func (s *Service) ResetQueryMemoForTest() { s.queryMemo = indexerQueryMemo{} }
