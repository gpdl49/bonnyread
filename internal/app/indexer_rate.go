package app

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/indexerstate"
	"github.com/gpdl49/bonnyread/internal/store/ent/indexerusage"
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

func budgetWindow(window string) int64 {
	if window == "hour" {
		return 3600
	}
	return 86400
}

// reserveIndexerRequest serializes quota and spacing through SQLite's immediate
// transactions. Keep both bucket sizes so changing the configured window does
// not reset recent usage.
func (app *App) reserveIndexerRequest(ctx context.Context, row *ent.Indexer, purpose string, now time.Time) (time.Time, error) {
	var slot time.Time
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := currentIndexer(ctx, tx.Catalog, row); err != nil {
			return err
		}
		state, err := indexerState(ctx, tx.Catalog, row.ID)
		if err != nil {
			return err
		}
		if state.CooldownMs > now.UnixMilli() {
			return &acquisition.RequestError{Class: "rate_limited", RetryAt: time.UnixMilli(state.CooldownMs)}
		}

		kind, limit, window := "query", row.Limits.QueryLimit, budgetWindow(row.Limits.QueryWindow)
		if purpose == "grab" {
			kind, limit, window = "grab", row.Limits.GrabLimit, budgetWindow(row.Limits.GrabWindow)
		}
		slot = time.UnixMilli(max(now.UnixMilli(), state.NextSlotMs))
		if deadline, ok := ctx.Deadline(); ok && !slot.Before(deadline) {
			return &acquisition.RequestError{Class: "spacing", RetryAt: slot}
		}
		bucket := slot.Unix() / window
		usage, err := tx.Catalog.IndexerUsage.Query().Where(indexerusage.IndexerIDEQ(row.ID),
			indexerusage.KindEQ(kind), indexerusage.WindowSecondsEQ(window), indexerusage.BucketEQ(bucket)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		var used, other int
		if usage != nil {
			used, other = usage.Used, usage.NonRssUsed
		}
		reserve := 0
		if kind == "query" && purpose != "rss" && row.EnableRss {
			interval := int64(row.RssIntervalMinutes * 60)
			reserve = int((window + interval - 1) / interval)
		}
		if limit > 0 && (used >= limit || (kind == "query" && purpose != "rss" && other >= limit-reserve)) {
			return &acquisition.RequestError{Class: "budget_denied", RetryAt: time.Unix((bucket+1)*window, 0)}
		}
		incrementOther := 0
		if purpose != "rss" {
			incrementOther = 1
		}
		for _, size := range []int64{3600, 86400} {
			if _, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), `
				INSERT INTO indexer_usages (indexer_id, kind, window_seconds, bucket, used, non_rss_used)
				VALUES (?, ?, ?, ?, 1, ?)
				ON CONFLICT (indexer_id, kind, window_seconds, bucket) DO UPDATE
				SET used = indexer_usages.used + 1, non_rss_used = indexer_usages.non_rss_used + excluded.non_rss_used
			`), row.ID, kind, size, slot.Unix()/size, incrementOther); err != nil {
				return err
			}
		}
		return state.Update().SetNextSlotMs(slot.UnixMilli() + int64(row.Limits.MinIntervalSeconds)*1000).Exec(ctx)
	})
	return slot, err
}

func (app *App) indexerRequest(ctx context.Context, row *ent.Indexer, purpose string, request func() error) error {
	for attempt := range 3 {
		if err := app.awaitIndexerSlot(ctx, row, purpose); err != nil {
			return err
		}
		err := request()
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

func (app *App) awaitIndexerSlot(ctx context.Context, row *ent.Indexer, purpose string) error {
	slot, err := app.reserveIndexerRequest(ctx, row, purpose, time.Now())
	if err != nil {
		return err
	}
	if err := waitIndexer(ctx, time.Until(slot)); err != nil {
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
