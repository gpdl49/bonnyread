package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/ratelimit"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexerstate"
)

var errIndexerChanged = errors.New("indexer settings changed")

func indexerState(ctx context.Context, catalog *ent.Client, id string) (*ent.IndexerState, error) {
	return catalog.IndexerState.Query().Where(indexerstate.IndexerIDEQ(id)).Only(ctx)
}

func currentIndexer(ctx context.Context, catalog *ent.Client, row *ent.Indexer) error {
	current, err := catalog.Indexer.Get(ctx, row.ID)
	switch {
	case ent.IsNotFound(err):
		return errIndexerChanged
	case err != nil:
		return err
	case current.Version != row.Version:
		return errIndexerChanged
	default:
		return nil
	}
}

// appLimiter holds the node's rate limiter. It is rebuilt if the store is
// replaced.
type appLimiter struct {
	mu      sync.Mutex
	db      *sql.DB
	limiter *ratelimit.Limiter
}

func (app *App) rateLimiter() *ratelimit.Limiter {
	app.limits.mu.Lock()
	defer app.limits.mu.Unlock()
	if db := app.store.State.DB; app.limits.db != db {
		app.limits.db, app.limits.limiter = db, ratelimit.New(db)
		// app.clock reads the identity clock on each call: tests replace it after Open.
		app.limits.limiter.Now = app.clock
	}
	return app.limits.limiter
}

// Indexer lanes on one rate key. Grabs have their own quota, so their lane
// comes first and ignores the RSS reserve on queries.
const (
	indexerLaneGrab      = "grab"
	indexerLaneRSS       = "rss"
	indexerLaneAutomatic = "automatic"
	indexerLaneBacklog   = "backlog"
)

// Both window sizes are always counted, so that changing the configured window
// does not reset recent usage.
var indexerWindows = map[string]time.Duration{"hour": time.Hour, "day": ratelimit.Day}

func indexerRateKey(id string) string { return "acq:indexer:" + id }

// indexerRateConfig describes an indexer's spacing, query and grab budgets and
// the queries reserved for RSS polls (ACQ-064 to ACQ-066).
func indexerRateConfig(row *ent.Indexer) ratelimit.KeyConfig {
	config := ratelimit.KeyConfig{Key: indexerRateKey(row.ID), Scope: ratelimit.Global,
		Interval: nativeMinInterval(row, time.Duration(row.Limits.MinIntervalSeconds)*time.Second)}
	for _, budget := range []struct {
		kind, window string
		limit        int
	}{{"query", row.Limits.QueryWindow, row.Limits.QueryLimit}, {"grab", row.Limits.GrabWindow, row.Limits.GrabLimit}} {
		if budget.window != "hour" {
			budget.window = "day"
		}
		for _, window := range []string{"hour", "day"} {
			// Lane reserves shape queries; the grab budget is the grab
			// lane's alone.
			quota := ratelimit.Quota{Name: budget.kind + "." + window, Window: indexerWindows[window], CountOnly: true,
				IgnoreLanes: budget.kind == "grab"}
			if window == budget.window && budget.limit > 0 {
				quota.Limit, quota.CountOnly = budget.limit, false
			}
			config.Quotas = append(config.Quotas, quota)
		}
	}
	interactive := float64(acquisition.DefaultInteractiveReservePercent) / 100
	reserve := 0.0
	if row.EnableRss && row.Limits.QueryLimit > 0 {
		window := int(budgetWindow(row.Limits.QueryWindow))
		interval := row.RssIntervalMinutes * 60
		reserve = min(1-interactive, float64((window+interval-1)/interval)/float64(row.Limits.QueryLimit))
	}
	backlog := row.Limits.BacklogSharePercent
	if backlog <= 0 || backlog > 100 {
		backlog = acquisition.DefaultBacklogSharePercent
	}
	// ACQ-066: RSS keeps ceil(window / interval) polls; interactive use
	// keeps a reserve no background lane may take (PLT-130); automatic
	// searches use the rest; backlog is capped at a share of it.
	config.Lanes = []ratelimit.Lane{
		{Name: indexerLaneGrab},
		{Name: indexerLaneRSS, Reserve: reserve},
		{Name: ratelimit.LaneInteractive, Reserve: interactive},
		{Name: indexerLaneAutomatic},
		{Name: indexerLaneBacklog, Cap: float64(backlog) / 100},
	}
	return config
}

// indexerLane maps a request purpose or budget class to its lane and quota
// kind.
func indexerLane(purpose string) (lane, kind string) {
	switch purpose {
	case "grab", "racing":
		return indexerLaneGrab, "grab"
	case "rss":
		return indexerLaneRSS, "query"
	case "interactive":
		return ratelimit.LaneInteractive, "query"
	case "backlog":
		return indexerLaneBacklog, "query"
	default:
		return indexerLaneAutomatic, "query"
	}
}

// IndexerBudget is Budget.Available (ACQ-068): how many more requests of a
// class (interactive, rss, automatic, backlog or grab) the indexer's budget
// admits now, and when it next frees capacity. n is -1 when no budget limits
// the class. It consumes nothing.
func (app *App) IndexerBudget(ctx context.Context, indexerID, class string) (int, time.Time, error) {
	row, err := app.store.Catalog.Indexer.Get(ctx, indexerID)
	if err != nil {
		return 0, time.Time{}, err
	}
	limiter := app.rateLimiter()
	if err := limiter.Register(ctx, indexerRateConfig(row)); err != nil {
		return 0, time.Time{}, err
	}
	lane, kind := indexerLane(class)
	return limiter.Available(ctx, indexerRateKey(row.ID), lane, kind+".hour", kind+".day")
}

// indexerBudgetClasses are the budget classes of IndexerBudget.
var indexerBudgetClasses = []string{"interactive", "rss", "automatic", "backlog", "grab"}

// indexerBudgets reads every indexer's remaining budget by class for
// bonnyread_acquisition_budget_remaining (ACQ-070). It consumes nothing; a
// class without a limit is left out.
func (app *App) indexerBudgets(ctx context.Context) (map[metrics.BudgetKey]int, error) {
	rows, err := app.store.Catalog.Indexer.Query().All(ctx)
	if err != nil {
		return nil, err
	}
	limiter := app.rateLimiter()
	budgets := map[metrics.BudgetKey]int{}
	for _, row := range rows {
		if err := limiter.Register(ctx, indexerRateConfig(row)); err != nil {
			return nil, err
		}
		for _, class := range indexerBudgetClasses {
			lane, kind := indexerLane(class)
			n, _, err := limiter.Available(ctx, indexerRateKey(row.ID), lane, kind+".hour", kind+".day")
			if err != nil {
				return nil, err
			}
			if n >= 0 {
				budgets[metrics.BudgetKey{Indexer: row.ID, Class: class}] = n
			}
		}
	}
	return budgets, nil
}

func budgetWindow(window string) int64 {
	if window == "hour" {
		return 3600
	}
	return 86400
}

// reserveIndexerRequest takes a slot and budget from the shared rate limiter
// and waits for the slot.
func (app *App) reserveIndexerRequest(ctx context.Context, row *ent.Indexer, purpose string) (time.Time, error) {
	if err := currentIndexer(ctx, app.store.Catalog, row); err != nil {
		return time.Time{}, err
	}
	limiter := app.rateLimiter()
	// SQLite keeps the limiter's cooldown in memory (PLT-132), so the indexer
	// state is what carries it over a restart. PostgreSQL uses its own clock.
	if !app.store.IsPostgres() {
		state, err := indexerState(ctx, app.store.Catalog, row.ID)
		if err != nil {
			return time.Time{}, err
		}
		now := time.Now()
		if limiter.Now != nil {
			now = limiter.Now()
		}
		if state.CooldownMs > now.UnixMilli() {
			return time.Time{}, &acquisition.RequestError{Class: "rate_limited", RetryAt: time.UnixMilli(state.CooldownMs)}
		}
	}
	if err := limiter.Register(ctx, indexerRateConfig(row)); err != nil {
		return time.Time{}, err
	}
	lane, kind := indexerLane(purpose)
	reservation, err := limiter.AcquireQuotas(ctx, indexerRateKey(row.ID), lane, kind+".hour", kind+".day")
	return reservation.Slot, indexerDenial(err)
}

// indexerDenial gives the limiter's denials the classes of upstream requests.
func indexerDenial(err error) error {
	var budget *ratelimit.ErrBudget
	var cooling *ratelimit.ErrCooldown
	var deadline *ratelimit.ErrDeadline
	denial := &acquisition.RequestError{}
	switch {
	case errors.As(err, &budget):
		denial.Class, denial.RetryAt = "budget_denied", budget.RetryAt
	case errors.As(err, &cooling):
		denial.Class, denial.RetryAt = "rate_limited", cooling.Until
	case errors.As(err, &deadline):
		denial.Class, denial.RetryAt = "spacing", deadline.Slot
	default:
		return err
	}
	return fmt.Errorf("%w: %w", denial, err)
}

// cooldownIndexer stops every node's requests after the indexer answered that
// it is rate limited (ACQ-064, PLT-131).
func (app *App) cooldownIndexer(ctx context.Context, row *ent.Indexer, outcome error) error {
	var upstream *acquisition.RequestError
	var ours *ratelimit.ErrCooldown
	if !errors.As(outcome, &upstream) || upstream.Class != "rate_limited" || errors.As(outcome, &ours) {
		return nil
	}
	length := time.Hour
	if !upstream.RetryAt.IsZero() {
		length = time.Until(upstream.RetryAt)
	}
	return app.rateLimiter().Cooldown(context.WithoutCancel(ctx), indexerRateKey(row.ID), length, "indexer rate limit")
}

func (app *App) indexerRequest(ctx context.Context, row *ent.Indexer, purpose string, request func() error) error {
	for attempt := range 3 {
		if err := app.awaitIndexerSlot(ctx, row, purpose); err != nil {
			return err
		}
		started := time.Now()
		err := request()
		observeIndexerRequest(row.ID, purpose, err, time.Since(started))
		if cooldownErr := app.cooldownIndexer(ctx, row, err); cooldownErr != nil {
			return errors.Join(err, cooldownErr)
		}
		var upstream *acquisition.RequestError
		if !errors.As(err, &upstream) || upstream.Class != "transient" || attempt == 2 {
			return err
		}
		if err := waitIndexer(ctx, time.Duration(100<<attempt)*time.Millisecond); err != nil {
			return err
		}
	}
	panic("unreachable indexer retry state")
}

// observeIndexerRequest records an outbound request in
// bonnyread_acquisition_requests_total and _request_seconds (ACQ-117). A
// failure that is not a classified tracker error counts as transient, as
// recordIndexerOutcome treats a deadline.
func observeIndexerRequest(indexerID, purpose string, err error, elapsed time.Duration) {
	class := ""
	if err != nil {
		class = "transient"
		var upstream *acquisition.RequestError
		if errors.As(err, &upstream) && upstream.Class != "" {
			class = upstream.Class
		}
	}
	series.AcquisitionRequest(indexerID, indexerFacet(purpose), class, elapsed)
}

// indexerFacet is the facet a request purpose uses (ACQ glossary).
func indexerFacet(purpose string) string {
	switch purpose {
	case "rss":
		return "rss"
	case "grab", "racing":
		return "grab"
	default:
		return "search"
	}
}

func (app *App) awaitIndexerSlot(ctx context.Context, row *ent.Indexer, purpose string) error {
	if _, err := app.reserveIndexerRequest(ctx, row, purpose); err != nil {
		return err
	}
	// A configuration edit can occur while a queued slot is waiting.
	return currentIndexer(ctx, app.store.Catalog, row)
}

func waitIndexer(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
