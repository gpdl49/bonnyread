package app

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/backlog"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/backlogrule"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchledger"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// The search queue (05-downloads.md §16). Each enabled BacklogRule has the
// schedule backlog:rule:<id>; its job, held under the rule's lease, queues
// the next batch of SearchIntents. One dispatcher, held under the queue
// lease, serves the lanes round-robin, checks indexer budgets and starts
// the searches. A search's completion sets its intent's outcome in the
// transaction that finishes the search (ACQ-090, DLD-118).

const (
	searchQueueDispatchKey = "system:search_queue.dispatch"
	dispatchPerRun         = 20
	// Lane throttles of DLD-111 and DLD-092 (OPN-012 defaults), per minute.
	addedPerMinute      = 10
	redownloadPerMinute = 2
)

// laneOrder is the round-robin order; user goes first (DLD-111).
var laneOrder = []searchintent.Lane{searchintent.LaneUser, searchintent.LaneRedownload, searchintent.LaneAdded, searchintent.LaneBacklog}

type backlogRuleArgs struct {
	RuleID int64 `json:"ruleId" river:"unique"`
}

func (backlogRuleArgs) Kind() string { return "backlog_rule" }

type searchQueueDispatchArgs struct{}

func (searchQueueDispatchArgs) Kind() string { return "search_queue_dispatch" }

func (app *App) addBacklogWorkers(workers *river.Workers) {
	river.AddWorker(workers, &backlogRuleWorker{app: app})
	river.AddWorker(workers, &searchQueueDispatchWorker{app: app})
}

func backlogRuleScheduleKey(id int64) string { return "backlog:rule:" + strconv.FormatInt(id, 10) }

// backlogRuleSchedule runs the rule every interval plus its deterministic
// jitter (DLD-117).
func backlogRuleSchedule(row *ent.BacklogRule) schedule.Def {
	interval := time.Duration(row.IntervalS) * time.Second
	every := interval + backlog.Jitter(row.ID, interval)
	return schedule.Def{Key: backlogRuleScheduleKey(row.ID), Kind: backlogRuleArgs{}.Kind(), Args: backlogRuleArgs{RuleID: row.ID},
		SpecKind: schedule.Interval, Spec: every.Truncate(time.Second).String(), Overlap: schedule.Skip,
		OwnerType: "backlog_rule", OwnerID: strconv.FormatInt(row.ID, 10)}
}

// backlogRuleChanged keeps a rule's schedule in step with it, in the
// rule's transaction.
func (app *App) backlogRuleChanged(ctx context.Context, tx *store.Tx, row *ent.BacklogRule) error {
	if !row.Enabled {
		return app.schedules().Delete(ctx, tx, backlogRuleScheduleKey(row.ID))
	}
	return app.schedules().Put(ctx, tx, backlogRuleSchedule(row))
}

// backlogRuleDeleted removes a rule's schedule.
func (app *App) backlogRuleDeleted(ctx context.Context, tx *store.Tx, row *ent.BacklogRule) error {
	return app.schedules().DeleteOwner(ctx, tx, "backlog_rule", strconv.FormatInt(row.ID, 10))
}

type backlogRuleWorker struct {
	river.WorkerDefaults[backlogRuleArgs]
	app *App
}

// Work runs one rule under its lease, so only one node queues its batch
// (HA, PLT-033).
func (w *backlogRuleWorker) Work(ctx context.Context, job *river.Job[backlogRuleArgs]) error {
	fence, err := w.app.store.Claim(ctx, backlogRuleScheduleKey(job.Args.RuleID), job.JobRow)
	if err != nil {
		return err
	}
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		_, err := w.app.runBacklogRule(ctx, tx, job.Args.RuleID)
		return err
	})
}

// runBacklogRule queues the rule's next batch and returns the number of
// intents it queued.
func (app *App) runBacklogRule(ctx context.Context, tx *store.Tx, id int64) (int, error) {
	rule, err := tx.Catalog.BacklogRule.Get(ctx, id)
	if ent.IsNotFound(err) {
		return 0, nil
	}
	if err != nil || !rule.Enabled {
		return 0, err
	}
	now := app.clock()
	update := rule.Update().SetLastRunAt(now)
	// The backlog lane pauses while enough downloads are actively moving
	// (DLD-117).
	if rule.ActiveDownloadCap > 0 {
		active, err := tx.Catalog.Download.Query().Where(download.PhaseEQ(download.PhaseDownloading),
			download.NoProgressSecondsEQ(0)).Count(ctx)
		if err != nil {
			return 0, err
		}
		if active >= rule.ActiveDownloadCap {
			return 0, update.Exec(ctx)
		}
	}
	spec := backlog.FromEnt(rule)
	set, err := backlog.Candidates(ctx, app.releaseParser, tx.Catalog, app.wantedQueries(tx.Catalog), spec, now)
	if err != nil {
		return 0, err
	}
	// Pairs with an open intent are already on their way (DLD-110 dedupe).
	open, err := tx.Catalog.SearchIntent.Query().Where(searchintent.StateIn(searchintent.StateQueued, searchintent.StateDispatched)).All(ctx)
	if err != nil {
		return 0, err
	}
	busy := map[string]bool{}
	for _, intent := range open {
		busy[strconv.FormatInt(intent.ItemID, 10)+":"+intent.SlotDefinitionID] = true
	}
	set.Candidates = slices.DeleteFunc(set.Candidates, func(c backlog.Candidate) bool {
		return busy[strconv.FormatInt(c.ItemID, 10)+":"+c.SlotDefinitionID]
	})
	cycle := rule.Cycle
	eligible := slices.ContainsFunc(set.Candidates, func(c backlog.Candidate) bool { return c.Eligible })
	// A new cycle starts only when the pool is exhausted and min_cycle has
	// passed since the cycle began (DLD-116).
	if !eligible && len(set.Candidates) > 0 && !now.Before(rule.CycleStartedAt.Add(time.Duration(rule.MinCycleS)*time.Second)) {
		cycle++
		update.SetCycle(cycle).SetCycleStartedAt(now)
		for i := range set.Candidates {
			set.Candidates[i].Eligible = true
		}
	}
	queued := 0
	for _, c := range backlog.Select(set.Candidates, string(rule.Selector), rule.Batch, backlog.Seed(rule.ID, cycle, now), now) {
		ok, err := enqueueSearchIntent(ctx, tx, searchIntentSpec{itemID: c.ItemID, slot: c.SlotDefinitionID,
			lane: searchintent.LaneBacklog, reason: string(c.Reasons[0]), ruleID: &rule.ID})
		if err != nil {
			return 0, err
		}
		if ok {
			queued++
		}
	}
	if err := update.Exec(ctx); err != nil {
		return 0, err
	}
	if queued > 0 {
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, searchQueueDispatchArgs{}, nil); err != nil {
			return 0, err
		}
	}
	return queued, nil
}

type searchIntentSpec struct {
	itemID    int64
	slot      string
	lane      searchintent.Lane
	reason    string
	ruleID    *int64
	createdBy *string
}

// enqueueSearchIntent queues an intent unless the (item, slot) pair already
// has an open intent in any lane (DLD-110 dedupe). It reports whether it
// queued one.
func enqueueSearchIntent(ctx context.Context, tx *store.Tx, s searchIntentSpec) (bool, error) {
	open, err := tx.Catalog.SearchIntent.Query().Where(searchintent.ItemIDEQ(s.itemID), searchintent.SlotDefinitionIDEQ(s.slot),
		searchintent.StateIn(searchintent.StateQueued, searchintent.StateDispatched)).Exist(ctx)
	if err != nil || open {
		return false, err
	}
	key := fmt.Sprintf("%d:%s:%s", s.itemID, s.slot, s.lane)
	err = tx.Catalog.SearchIntent.Create().SetItemID(s.itemID).SetSlotDefinitionID(s.slot).SetLane(s.lane).SetReason(s.reason).
		SetDedupeKey(key).SetNillableRuleID(s.ruleID).SetNillableCreatedBy(s.createdBy).Exec(ctx)
	return err == nil, err
}

// queueItemSearch queues an intent for every slot of an item in a lane and
// wakes the dispatcher. It reports how many intents it queued; a slot that
// already has an open intent keeps it (DLD-110).
func (app *App) queueItemSearch(ctx context.Context, tx *store.Tx, itemID int64, lane searchintent.Lane, reason string, createdBy *string) (int, error) {
	slots, err := tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(itemID)).Order(ent.Asc(itemslot.FieldID)).All(ctx)
	if err != nil {
		return 0, err
	}
	queued := 0
	for _, slot := range slots {
		ok, err := enqueueSearchIntent(ctx, tx, searchIntentSpec{itemID: itemID, slot: slot.SlotDefinitionID, lane: lane,
			reason: reason, createdBy: createdBy})
		if err != nil {
			return queued, err
		}
		if ok {
			queued++
		}
	}
	if queued > 0 {
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, searchQueueDispatchArgs{}, nil); err != nil {
			return queued, err
		}
	}
	return queued, nil
}

// recordUserSearch records a user's "search now" as a user-lane intent
// (DLD-110, DLD-111). The user lane has no throttle beyond the indexer
// budget, so the intent is dispatched at once with the search the caller
// just started; the search's completion sets its outcome (DLD-118). Results
// stay for the user to choose from: only queue-started searches grab on
// their own. A slot whose user intent is still open keeps it.
func recordUserSearch(ctx context.Context, tx *store.Tx, itemID int64, slots []string, searchID string, userID string, now time.Time) error {
	var createdBy *string
	if userID != "" {
		createdBy = &userID
	}
	for _, slot := range slots {
		key := fmt.Sprintf("%d:%s:%s", itemID, slot, searchintent.LaneUser)
		open, err := tx.Catalog.SearchIntent.Query().Where(searchintent.DedupeKeyEQ(key)).Exist(ctx)
		if err != nil {
			return err
		}
		if open {
			continue
		}
		intent, err := tx.Catalog.SearchIntent.Create().SetItemID(itemID).SetSlotDefinitionID(slot).SetLane(searchintent.LaneUser).
			SetReason("search_now").SetDedupeKey(key).SetNillableCreatedBy(createdBy).SetState(searchintent.StateDispatched).
			SetSearchID(searchID).SetDispatchedAt(now).Save(ctx)
		if err != nil {
			return err
		}
		if err := recordSearchLedger(ctx, tx, intent, now, "dispatched"); err != nil {
			return err
		}
	}
	return nil
}

// itemSlotDefinitions returns the slot definitions of an item's slots.
func itemSlotDefinitions(ctx context.Context, tx *store.Tx, itemID int64) ([]string, error) {
	return tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(itemID)).Order(ent.Asc(itemslot.FieldID)).
		Select(itemslot.FieldSlotDefinitionID).Strings(ctx)
}

type searchQueueDispatchWorker struct {
	river.WorkerDefaults[searchQueueDispatchArgs]
	app *App
}

// Work drains the queue under the queue lease: one dispatcher cluster-wide.
func (w *searchQueueDispatchWorker) Work(ctx context.Context, job *river.Job[searchQueueDispatchArgs]) error {
	fence, err := w.app.store.Claim(ctx, "search-queue:dispatch", job.JobRow)
	if err != nil {
		return err
	}
	budgets, err := w.app.searchBudgets(ctx)
	if err != nil {
		return err
	}
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		_, err := w.app.dispatchSearchQueue(ctx, tx, budgets)
		return err
	})
}

// budgetFunc is Budget.Available(indexer, class) (ACQ-068); tests replace
// it.
type budgetFunc func(ctx context.Context, indexerID, class string) (int, time.Time, error)

func (app *App) searchBudget() budgetFunc {
	if app.budgetOverride != nil {
		return app.budgetOverride
	}
	return app.managed.IndexerBudget
}

// searchKinds are the (search kind, budget class) pairs searchKind returns.
var searchKinds = [][2]string{{"movie", "automatic"}, {"movie", "backlog"}, {"tv", "interactive"}}

// searchBudgets checks every search kind's budget before the dispatch
// transaction opens. The rate limiter shares the SQLite store's single
// connection, so it cannot be asked from inside a transaction.
func (app *App) searchBudgets(ctx context.Context) (map[string]budgetState, error) {
	budgets := make(map[string]budgetState, len(searchKinds))
	for _, k := range searchKinds {
		state, err := app.checkBudget(ctx, app.store.Catalog, k[0], k[1])
		if err != nil {
			return nil, err
		}
		budgets[k[0]+":"+k[1]] = state
	}
	return budgets, nil
}

// dispatchSearchQueue starts up to dispatchPerRun queued searches and
// returns how many it started.
func (app *App) dispatchSearchQueue(ctx context.Context, tx *store.Tx, budgets map[string]budgetState) (int, error) {
	now := app.clock()
	// A dispatched search that never reported completion (its job failed
	// for good) ends when its results would have expired.
	if err := tx.Catalog.SearchIntent.Update().Where(searchintent.StateEQ(searchintent.StateDispatched),
		searchintent.DispatchedAtLT(now.Add(-indexerSearchTTL))).SetState(searchintent.StateDone).ClearDedupeKey().
		SetFinishedAt(now).SetOutcome(&model.SearchOutcome{Result: "expired"}).Exec(ctx); err != nil {
		return 0, err
	}
	queued, err := tx.Catalog.SearchIntent.Query().Where(searchintent.StateEQ(searchintent.StateQueued),
		searchintent.Or(searchintent.NotBeforeIsNil(), searchintent.NotBeforeLTE(now))).
		WithItem().Order(ent.Asc(searchintent.FieldID)).Limit(500).All(ctx)
	if err != nil || len(queued) == 0 {
		return 0, err
	}
	lanes := map[searchintent.Lane][]*ent.SearchIntent{}
	for _, intent := range queued {
		lanes[intent.Lane] = append(lanes[intent.Lane], intent)
	}
	quota := map[searchintent.Lane]int{searchintent.LaneUser: dispatchPerRun, searchintent.LaneBacklog: dispatchPerRun}
	for lane, perMinute := range map[searchintent.Lane]int{searchintent.LaneAdded: addedPerMinute, searchintent.LaneRedownload: redownloadPerMinute} {
		recent, err := tx.Catalog.SearchIntent.Query().Where(searchintent.LaneEQ(lane),
			searchintent.DispatchedAtGT(now.Add(-time.Minute))).Count(ctx)
		if err != nil {
			return 0, err
		}
		quota[lane] = max(perMinute-recent, 0)
	}
	started := 0
	for started < dispatchPerRun {
		progressed := false
		for _, lane := range laneOrder {
			if started >= dispatchPerRun || len(lanes[lane]) == 0 || quota[lane] == 0 {
				continue
			}
			intent := lanes[lane][0]
			lanes[lane] = lanes[lane][1:]
			progressed = true
			ok, err := app.dispatchSearchIntent(ctx, tx, intent, budgets, now)
			if err != nil {
				return started, err
			}
			if ok {
				started++
				quota[lane]--
				series.BacklogSearch(string(lane))
			}
		}
		if !progressed {
			break
		}
	}
	return started, nil
}

type budgetState struct {
	available bool
	resetAt   time.Time
}

// searchKind says which search path an intent's item takes, and the
// indexer budget class that path spends: a movie search from the backlog
// lane spends "backlog", any other movie search "automatic", and TV episode
// searches "interactive" (the only mode of the TV search path).
func searchKind(it *ent.Item, lane searchintent.Lane) (kind, class string) {
	if it.Kind == item.KindEpisode {
		return "tv", "interactive"
	}
	if lane == searchintent.LaneBacklog {
		return "movie", "backlog"
	}
	return "movie", "automatic"
}

// checkBudget asks every indexer the search path would use for budget
// (DLD-112, ACQ-068). Any indexer with budget lets the search run; with
// none, it reports the earliest reset.
func (app *App) checkBudget(ctx context.Context, catalog *ent.Client, kind, class string) (budgetState, error) {
	q := catalog.Indexer.Query()
	if kind == "tv" {
		q = q.Where(indexer.EnableInteractiveSearchEQ(true))
	} else {
		q = q.Where(indexer.EnableAutoSearchEQ(true))
	}
	ids, err := q.IDs(ctx)
	if err != nil {
		return budgetState{}, err
	}
	var state budgetState
	budget := app.searchBudget()
	for _, id := range ids {
		n, reset, err := budget(ctx, id, class)
		if err != nil {
			return state, err
		}
		if n != 0 {
			state.available = true
			return state, nil
		}
		if !reset.IsZero() && (state.resetAt.IsZero() || reset.Before(state.resetAt)) {
			state.resetAt = reset
		}
	}
	return state, nil
}

func endIntent(ctx context.Context, intent *ent.SearchIntent, state searchintent.State, outcome model.SearchOutcome, now time.Time) error {
	return intent.Update().SetState(state).ClearDedupeKey().SetFinishedAt(now).SetOutcome(&outcome).Exec(ctx)
}

// dispatchSearchIntent starts one intent's search. Without budget it
// leaves the intent queued until the reported reset, consuming nothing
// (DLD-112). It reports whether a search started.
func (app *App) dispatchSearchIntent(ctx context.Context, tx *store.Tx, intent *ent.SearchIntent, budgets map[string]budgetState, now time.Time) (bool, error) {
	it := intent.Edges.Item
	slot, err := tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(intent.ItemID), itemslot.SlotDefinitionIDEQ(intent.SlotDefinitionID)).Only(ctx)
	if ent.IsNotFound(err) || it == nil {
		return false, endIntent(ctx, intent, searchintent.StateDropped, model.SearchOutcome{Result: "dropped", Reason: "not_in_library"}, now)
	}
	if err != nil {
		return false, err
	}
	kind, class := searchKind(it, intent.Lane)
	state := budgets[kind+":"+class] // unchecked reads as no indexer
	if !state.available {
		if state.resetAt.IsZero() {
			// No indexer can run this search: leave it queued and look
			// again on a later pass.
			return false, intent.Update().SetNotBefore(now.Add(time.Minute)).Exec(ctx)
		}
		return false, intent.Update().SetNotBefore(state.resetAt).Exec(ctx)
	}
	var searchID string
	switch kind {
	case "tv":
		q := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(slot.ID))
		withTVSearchSlot(q)
		loaded, err := q.Only(ctx)
		if err != nil {
			return false, err
		}
		if !eligibleTVSearch(loaded, now) {
			return false, endIntent(ctx, intent, searchintent.StateDropped, model.SearchOutcome{Result: "dropped", Reason: "not_eligible"}, now)
		}
		search, err := tx.QueueTVSearch(ctx, slot.ID)
		if err != nil {
			return false, endIntent(ctx, intent, searchintent.StateDropped, model.SearchOutcome{Result: "dropped", Reason: "not_acquirable"}, now)
		}
		searchID = search.ID
		// Queue-dispatched TV searches grab on their own (EVL-093).
		if _, err := app.enqueue(ctx, tx, workArgs{Action: tvSearchAction, Target: searchID, Owner: app.server.OwnerName, Automatic: true}, 0); err != nil {
			return false, err
		}
	default:
		id, err := uuid.NewV7()
		if err != nil {
			return false, err
		}
		searchID = id.String()
		if err := tx.Catalog.Search.Create().SetID(searchID).SetItemID(intent.ItemID).Exec(ctx); err != nil {
			return false, err
		}
		if _, err := app.enqueue(ctx, tx, workArgs{Action: "search", ItemID: intent.ItemID, Target: searchID,
			Owner: app.server.OwnerName, Automatic: true, Backlog: class == "backlog"}, 0); err != nil {
			return false, err
		}
	}
	if err := intent.Update().SetState(searchintent.StateDispatched).SetSearchID(searchID).SetDispatchedAt(now).Exec(ctx); err != nil {
		return false, err
	}
	return true, recordSearchLedger(ctx, tx, intent, now, "dispatched")
}

// recordSearchLedger notes the pair's search and the rule cycle it counts
// toward (DLD-116).
func recordSearchLedger(ctx context.Context, tx *store.Tx, intent *ent.SearchIntent, now time.Time, outcome string) error {
	var cycle int64
	if intent.RuleID != nil {
		rule, err := tx.Catalog.BacklogRule.Query().Where(backlogrule.IDEQ(*intent.RuleID)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return err
		}
		if rule != nil {
			cycle = rule.Cycle
		}
	}
	ledger, err := tx.Catalog.SearchLedger.Query().Where(searchledger.ItemIDEQ(intent.ItemID),
		searchledger.SlotDefinitionIDEQ(intent.SlotDefinitionID)).Only(ctx)
	switch {
	case ent.IsNotFound(err):
		return tx.Catalog.SearchLedger.Create().SetItemID(intent.ItemID).SetSlotDefinitionID(intent.SlotDefinitionID).
			SetNillableRuleID(intent.RuleID).SetCycleID(cycle).SetLastSearchedAt(now).SetLastOutcome(outcome).Exec(ctx)
	case err != nil:
		return err
	}
	update := ledger.Update().SetLastSearchedAt(now).SetLastOutcome(outcome)
	if intent.RuleID != nil {
		update.SetRuleID(*intent.RuleID).SetCycleID(cycle)
	}
	return update.Exec(ctx)
}

// searchCompleted is the SearchCompleted{search_id} signal (ACQ-090). It
// runs in the transaction that finishes the search and sets the outcome of
// the intent that dispatched it (DLD-118), with the downloads the search
// grabbed when the search path committed them in the same transaction
// (OPN-209).
func searchCompleted(ctx context.Context, tx *store.Tx, searchID, result string, grabbed ...string) error {
	intents, err := tx.Catalog.SearchIntent.Query().Where(searchintent.SearchIDEQ(searchID),
		searchintent.StateEQ(searchintent.StateDispatched)).All(ctx)
	if err != nil || len(intents) == 0 {
		return err
	}
	now := time.Now().UTC()
	for _, intent := range intents {
		if err := endIntent(ctx, intent, searchintent.StateDone, model.SearchOutcome{Result: result, Grabbed: grabbed}, now); err != nil {
			return err
		}
		if err := tx.Catalog.SearchLedger.Update().Where(searchledger.ItemIDEQ(intent.ItemID),
			searchledger.SlotDefinitionIDEQ(intent.SlotDefinitionID)).SetLastOutcome(result).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

// ListSearchQueue lists search intents, newest first.
func (app *App) ListSearchQueue(ctx context.Context, params gen.ListSearchQueueParams) (gen.SearchIntentPage, error) {
	const scope = "search-queue\x00"
	limit := valueOr(params.Limit, 50)
	key := scope + string(valueOr(params.State, "")) + "\x00"
	before, err := wantedCursor(valueOr(params.Cursor, ""), key)
	if err != nil {
		return gen.SearchIntentPage{}, err
	}
	q := app.store.Catalog.SearchIntent.Query()
	if params.State != nil {
		q = q.Where(searchintent.StateEQ(searchintent.State(*params.State)))
	}
	if before > 0 {
		q = q.Where(searchintent.IDLT(before))
	}
	rows, err := q.Order(ent.Desc(searchintent.FieldID)).Limit(limit + 1).All(ctx)
	if err != nil {
		return gen.SearchIntentPage{}, err
	}
	page := gen.SearchIntentPage{Items: []gen.SearchIntent{}, NextCursor: nullable.NewNullNullable[string]()}
	if len(rows) > limit {
		rows = rows[:limit]
		page.NextCursor = nullable.NewNullableWithValue(base64.RawURLEncoding.EncodeToString(
			[]byte(key + strconv.FormatInt(rows[len(rows)-1].ID, 10))))
	}
	for _, row := range rows {
		item := gen.SearchIntent{Id: strconv.FormatInt(row.ID, 10), ItemId: strconv.FormatInt(row.ItemID, 10),
			Slot: row.SlotDefinitionID, Lane: gen.SearchIntentLane(row.Lane), State: string(row.State), Reason: row.Reason,
			RuleId: row.RuleID, NotBefore: row.NotBefore, SearchId: row.SearchID, CreatedAt: row.CreatedAt,
			DispatchedAt: row.DispatchedAt, FinishedAt: row.FinishedAt}
		if o := row.Outcome; o != nil {
			item.Outcome = &struct {
				Grabbed *[]string `json:"grabbed,omitempty"`
				Reason  *string   `json:"reason,omitempty"`
				Result  string    `json:"result"`
			}{Result: o.Result}
			if o.Reason != "" {
				item.Outcome.Reason = &o.Reason
			}
			if len(o.Grabbed) > 0 {
				item.Outcome.Grabbed = &o.Grabbed
			}
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}

func wantedCursor(cursor, key string) (int64, error) {
	if cursor == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	value, found := strings.CutPrefix(string(raw), key)
	id, parseErr := strconv.ParseInt(value, 10, 64)
	if err != nil || !found || parseErr != nil || id <= 0 {
		return 0, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list.")
	}
	return id, nil
}

// AcknowledgeSearchRecurrence lifts a pair's recurrence exclusion
// (DLD-093).
func (app *App) AcknowledgeSearchRecurrence(ctx context.Context, itemID, slot string) error {
	id, err := strconv.ParseInt(itemID, 10, 64)
	if err != nil {
		return problem(http.StatusNotFound, "not_found", "Item slot not found.")
	}
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		exists, err := tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(id), itemslot.SlotDefinitionIDEQ(slot)).Exist(ctx)
		if err != nil {
			return err
		}
		if !exists {
			return problem(http.StatusNotFound, "not_found", "Item slot not found.")
		}
		now := app.clock()
		n, err := tx.Catalog.SearchLedger.Update().Where(searchledger.ItemIDEQ(id), searchledger.SlotDefinitionIDEQ(slot)).
			SetRecurrenceAckAt(now).Save(ctx)
		if err != nil {
			return err
		}
		if n == 0 {
			// Never searched yet: keep the acknowledgement on a ledger row
			// whose search time predates every cycle.
			if err := tx.Catalog.SearchLedger.Create().SetItemID(id).SetSlotDefinitionID(slot).SetLastSearchedAt(time.Unix(0, 0).UTC()).
				SetRecurrenceAckAt(now).Exec(ctx); err != nil {
				return err
			}
		}
		return audit.Record(identity.AuditRecord{Action: "search.recurrence_acknowledged", TargetType: "item_slot",
			TargetID: itemID + ":" + slot, Outcome: auditevent.OutcomeOk})
	})
}
