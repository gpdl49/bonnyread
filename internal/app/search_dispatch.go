package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/backlog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
)

// setupSearchQueue supplies kind routes from app until R8 moves their
// eligibility checks and workflow enqueue calls to kinds/movie and kinds/tv.
func (app *App) setupSearchQueue() {
	automatic := managed.DispatchRoute{ID: "movie:automatic", BudgetClass: "automatic", Start: app.movieSearch().Dispatch(false)}
	backlogRoute := managed.DispatchRoute{ID: "movie:backlog", BudgetClass: "backlog", Start: app.movieSearch().Dispatch(true)}
	interactive := managed.DispatchRoute{ID: "tv:interactive", BudgetClass: "interactive", Interactive: true, Start: app.startQueuedTVSearch}
	app.managed.ConfigureSearchQueue(
		func(ctx context.Context, catalog *ent.Client, rule backlog.Rule, now time.Time) (backlog.Set, error) {
			return backlog.Candidates(ctx, app.releaseParser, catalog, app.wantedQueries(catalog), rule, now)
		},
		func(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, id int64, name, action string) error {
			return profiles.ProfileChanged(ctx, tx, audit, "backlog_rule", id, name, action)
		},
		func(it *ent.Item, lane searchintent.Lane) managed.DispatchRoute {
			if it.Kind == item.KindEpisode {
				return interactive
			}
			if lane == searchintent.LaneBacklog {
				return backlogRoute
			}
			return automatic
		},
		automatic, backlogRoute, interactive,
	)
}

func (app *App) startQueuedTVSearch(ctx context.Context, tx *store.Tx, _ *ent.SearchIntent, slot *ent.ItemSlot, now time.Time) (string, string, error) {
	q := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(slot.ID))
	withTVSearchSlot(q)
	loaded, err := q.Only(ctx)
	if err != nil {
		return "", "", err
	}
	if !eligibleTVSearch(loaded, now) {
		return "", "not_eligible", nil
	}
	search, err := tx.QueueTVSearch(ctx, slot.ID)
	if err != nil {
		return "", "not_acquirable", nil
	}
	// Queue-dispatched TV searches grab on their own (EVL-093).
	_, err = app.enqueue(ctx, tx, workArgs{Action: tvSearchAction, Target: search.ID, Owner: app.server.OwnerName, Automatic: true}, 0)
	return search.ID, "", err
}
