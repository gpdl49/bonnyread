package managed

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/backlog"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/library/movieavailability"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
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
	SearchQueueDispatchKey = "system:search_queue.dispatch"
	dispatchPerRun         = 20
	// Lane throttles of DLD-111 and DLD-092 (OPN-012 defaults), per minute.
	addedPerMinute      = 10
	redownloadPerMinute = 2
)

// laneOrder is the round-robin order; user goes first (DLD-111).
var laneOrder = []searchintent.Lane{searchintent.LaneUser, searchintent.LaneRedownload, searchintent.LaneAdded, searchintent.LaneBacklog}

type BacklogRuleArgs struct {
	RuleID int64 `json:"ruleId" river:"unique"`
}

func (BacklogRuleArgs) Kind() string { return "backlog_rule" }

type SearchQueueDispatchArgs struct{}

func (SearchQueueDispatchArgs) Kind() string { return "search_queue_dispatch" }

func BacklogRuleScheduleKey(id int64) string { return "backlog:rule:" + strconv.FormatInt(id, 10) }

// backlogRuleSchedule runs the rule every interval plus its deterministic
// jitter (DLD-117).
func BacklogRuleSchedule(row *ent.BacklogRule) schedule.Def {
	interval := time.Duration(row.IntervalS) * time.Second
	every := interval + backlog.Jitter(row.ID, interval)
	return schedule.Def{Key: BacklogRuleScheduleKey(row.ID), Kind: BacklogRuleArgs{}.Kind(), Args: BacklogRuleArgs{RuleID: row.ID},
		SpecKind: schedule.Interval, Spec: every.Truncate(time.Second).String(), Overlap: schedule.Skip,
		OwnerType: "backlog_rule", OwnerID: strconv.FormatInt(row.ID, 10)}
}

// backlogRuleChanged keeps a rule's schedule in step with it, in the
// rule's transaction.
func (app *Service) backlogRuleChanged(ctx context.Context, tx *store.Tx, row *ent.BacklogRule) error {
	if !row.Enabled {
		return app.schedules().Delete(ctx, tx, BacklogRuleScheduleKey(row.ID))
	}
	return app.schedules().Put(ctx, tx, BacklogRuleSchedule(row))
}

// backlogRuleDeleted removes a rule's schedule.
func (app *Service) backlogRuleDeleted(ctx context.Context, tx *store.Tx, row *ent.BacklogRule) error {
	return app.schedules().DeleteOwner(ctx, tx, "backlog_rule", strconv.FormatInt(row.ID, 10))
}

type backlogRuleWorker struct {
	river.WorkerDefaults[BacklogRuleArgs]
	app *Service
}

// Work runs one rule under its lease, so only one node queues its batch
// (HA, PLT-033).
func (w *backlogRuleWorker) Work(ctx context.Context, job *river.Job[BacklogRuleArgs]) error {
	fence, err := w.app.store.Claim(ctx, BacklogRuleScheduleKey(job.Args.RuleID), job.JobRow)
	if err != nil {
		return err
	}
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		_, err := w.app.RunBacklogRule(ctx, tx, job.Args.RuleID)
		return err
	})
}

// runBacklogRule queues the rule's next batch and returns the number of
// intents it queued.
func (app *Service) RunBacklogRule(ctx context.Context, tx *store.Tx, id int64) (int, error) {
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
	set, err := app.backlogCandidates(ctx, tx.Catalog, spec, now)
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
		ok, err := EnqueueSearchIntent(ctx, tx, SearchIntentInput{ItemID: c.ItemID, Slot: c.SlotDefinitionID,
			Lane: searchintent.LaneBacklog, Reason: string(c.Reasons[0]), RuleID: &rule.ID})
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
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, SearchQueueDispatchArgs{}, nil); err != nil {
			return 0, err
		}
	}
	return queued, nil
}

type SearchIntentInput struct {
	ItemID    int64
	Slot      string
	Lane      searchintent.Lane
	Reason    string
	RuleID    *int64
	CreatedBy *string
}

// enqueueSearchIntent queues an intent unless the (item, slot) pair already
// has an open intent in any lane (DLD-110 dedupe). It reports whether it
// queued one.
func EnqueueSearchIntent(ctx context.Context, tx *store.Tx, s SearchIntentInput) (bool, error) {
	open, err := tx.Catalog.SearchIntent.Query().Where(searchintent.ItemIDEQ(s.ItemID), searchintent.SlotDefinitionIDEQ(s.Slot),
		searchintent.StateIn(searchintent.StateQueued, searchintent.StateDispatched)).Exist(ctx)
	if err != nil || open {
		return false, err
	}
	key := fmt.Sprintf("%d:%s:%s", s.ItemID, s.Slot, s.Lane)
	err = tx.Catalog.SearchIntent.Create().SetItemID(s.ItemID).SetSlotDefinitionID(s.Slot).SetLane(s.Lane).SetReason(s.Reason).
		SetDedupeKey(key).SetNillableRuleID(s.RuleID).SetNillableCreatedBy(s.CreatedBy).Exec(ctx)
	return err == nil, err
}

// queueItemSearch queues an intent for every slot of an item in a lane and
// wakes the dispatcher. It reports how many intents it queued; a slot that
// already has an open intent keeps it (DLD-110).
func (app *Service) QueueItemSearch(ctx context.Context, tx *store.Tx, itemID int64, lane searchintent.Lane, reason string, createdBy *string) (int, error) {
	slots, err := tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(itemID)).Order(ent.Asc(itemslot.FieldID)).All(ctx)
	if err != nil {
		return 0, err
	}
	queued := 0
	for _, slot := range slots {
		ok, err := EnqueueSearchIntent(ctx, tx, SearchIntentInput{ItemID: itemID, Slot: slot.SlotDefinitionID, Lane: lane,
			Reason: reason, CreatedBy: createdBy})
		if err != nil {
			return queued, err
		}
		if ok {
			queued++
		}
	}
	if queued > 0 {
		if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, SearchQueueDispatchArgs{}, nil); err != nil {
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
func RecordUserSearch(ctx context.Context, tx *store.Tx, itemID int64, slots []string, searchID string, userID string, now time.Time) error {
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
func ItemSlotDefinitions(ctx context.Context, tx *store.Tx, itemID int64) ([]string, error) {
	return tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(itemID)).Order(ent.Asc(itemslot.FieldID)).
		Select(itemslot.FieldSlotDefinitionID).Strings(ctx)
}

type searchQueueDispatchWorker struct {
	river.WorkerDefaults[SearchQueueDispatchArgs]
	app *Service
}

// Work drains the queue under the queue lease: one dispatcher cluster-wide.
func (w *searchQueueDispatchWorker) Work(ctx context.Context, job *river.Job[SearchQueueDispatchArgs]) error {
	fence, err := w.app.store.Claim(ctx, "search-queue:dispatch", job.JobRow)
	if err != nil {
		return err
	}
	budgets, err := w.app.SearchBudgets(ctx)
	if err != nil {
		return err
	}
	return store.Complete(ctx, w.app.store, fence, job, func(tx *store.Tx) error {
		_, err := w.app.DispatchSearchQueue(ctx, tx, budgets)
		return err
	})
}

// budgetFunc is Budget.Available(indexer, class) (ACQ-068); tests replace
// it.
type BudgetFunc func(ctx context.Context, indexerID, class string) (int, time.Time, error)

func (app *Service) searchBudget() BudgetFunc {
	if app.budgetOverride != nil {
		return app.budgetOverride
	}
	return app.IndexerBudget
}

// searchBudgets checks every search kind's budget before the dispatch
// transaction opens. The rate limiter shares the SQLite store's single
// connection, so it cannot be asked from inside a transaction.
func (app *Service) SearchBudgets(ctx context.Context) (map[string]budgetState, error) {
	budgets := make(map[string]budgetState, len(app.dispatchRoutes))
	for _, route := range app.dispatchRoutes {
		state, err := app.checkBudget(ctx, app.store.Catalog, route)
		if err != nil {
			return nil, err
		}
		budgets[route.ID] = state
	}
	return budgets, nil
}

// dispatchSearchQueue starts up to dispatchPerRun queued searches and
// returns how many it started.
func (app *Service) DispatchSearchQueue(ctx context.Context, tx *store.Tx, budgets map[string]budgetState) (int, error) {
	now := app.clock()
	// A dispatched search that never reported completion (its job failed
	// for good) ends when its results would have expired.
	if err := tx.Catalog.SearchIntent.Update().Where(searchintent.StateEQ(searchintent.StateDispatched),
		searchintent.DispatchedAtLT(now.Add(-IndexerSearchTTL))).SetState(searchintent.StateDone).ClearDedupeKey().
		SetFinishedAt(now).SetOutcome(&model.SearchOutcome{Result: "expired"}).Exec(ctx); err != nil {
		return 0, err
	}
	lanes := map[searchintent.Lane][]*ent.SearchIntent{}
	for _, lane := range laneOrder {
		queued, err := tx.Catalog.SearchIntent.Query().Where(searchintent.StateEQ(searchintent.StateQueued),
			searchintent.LaneEQ(lane), searchintent.Or(searchintent.NotBeforeIsNil(), searchintent.NotBeforeLTE(now))).
			WithItem().Order(ent.Asc(searchintent.FieldID)).Limit(500).All(ctx)
		if err != nil {
			return 0, err
		}
		lanes[lane] = queued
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

// checkBudget asks every indexer the search path would use for budget
// (DLD-112, ACQ-068). Any indexer with budget lets the search run; with
// none, it reports the earliest reset.
func (app *Service) checkBudget(ctx context.Context, catalog *ent.Client, route DispatchRoute) (budgetState, error) {
	q := catalog.Indexer.Query()
	q = q.Where(indexer.EnableAutoSearchEQ(true), indexer.DriverNEQ(indexer.DriverRss))
	ids, err := q.IDs(ctx)
	if err != nil {
		return budgetState{}, err
	}
	var state budgetState
	budget := app.searchBudget()
	for _, id := range ids {
		n, reset, err := budget(ctx, id, route.BudgetClass)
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
func (app *Service) dispatchSearchIntent(ctx context.Context, tx *store.Tx, intent *ent.SearchIntent, budgets map[string]budgetState, now time.Time) (bool, error) {
	it := intent.Edges.Item
	slot, err := tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(intent.ItemID), itemslot.SlotDefinitionIDEQ(intent.SlotDefinitionID)).Only(ctx)
	if ent.IsNotFound(err) || it == nil {
		return false, endIntent(ctx, intent, searchintent.StateDropped, model.SearchOutcome{Result: "dropped", Reason: "not_in_library"}, now)
	}
	if err != nil {
		return false, err
	}
	if slot.SearchHold && intent.Lane != searchintent.LaneUser {
		return false, endIntent(ctx, intent, searchintent.StateDropped, model.SearchOutcome{Result: "dropped", Reason: "search_hold"}, now)
	}
	if it.Kind == item.KindMovie && intent.Lane != searchintent.LaneUser {
		status, err := movieavailability.ForItem(ctx, tx.Catalog, it.ID, slot.TitleSlotID, now)
		if err != nil {
			return false, err
		}
		if !status.Available {
			return false, intent.Update().SetNotBefore(status.WakeAt()).Exec(ctx)
		}
	}
	route := app.routeSearch(it, intent.Lane)
	state := budgets[route.ID] // unchecked reads as no indexer
	if !state.available {
		if state.resetAt.IsZero() {
			// No indexer can run this search: leave it queued and look
			// again on a later pass.
			return false, intent.Update().SetNotBefore(now.Add(time.Minute)).Exec(ctx)
		}
		return false, intent.Update().SetNotBefore(state.resetAt).Exec(ctx)
	}
	searchID, drop, err := route.Start(ctx, tx, intent, slot, now)
	if err != nil {
		return false, err
	}
	if drop != "" {
		return false, endIntent(ctx, intent, searchintent.StateDropped, model.SearchOutcome{Result: "dropped", Reason: drop}, now)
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
func SearchCompleted(ctx context.Context, tx *store.Tx, searchID, result string, grabbed ...string) error {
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
func (app *Service) ListSearchQueue(ctx context.Context, state *searchintent.State, before int64, limit int) ([]*ent.SearchIntent, error) {
	q := app.store.Catalog.SearchIntent.Query()
	if state != nil {
		q = q.Where(searchintent.StateEQ(*state))
	}
	if before > 0 {
		q = q.Where(searchintent.IDLT(before))
	}
	return q.Order(ent.Desc(searchintent.FieldID)).Limit(limit + 1).All(ctx)
}

// AcknowledgeSearchRecurrence lifts a pair's recurrence exclusion
// (DLD-093).
func (app *Service) AcknowledgeSearchRecurrence(ctx context.Context, itemID, slot string) error {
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

func (app *Service) ReconcileBacklogSchedules(ctx context.Context, tx *store.Tx) error {
	// The backlog rules replace the 15-minute automatic movie search
	// (DLD-113); its schedule is removed and each enabled rule has one.
	if err := app.schedules().Delete(ctx, tx, RetiredAutomaticScheduleKey); err != nil {
		return err
	}
	rules, err := tx.Catalog.BacklogRule.Query().All(ctx)
	if err != nil {
		return err
	}
	for _, rule := range rules {
		if err := app.backlogRuleChanged(ctx, tx, rule); err != nil {
			return err
		}
	}
	return nil
}

const RetiredAutomaticScheduleKey = "system:indexer.automatic"

type DispatchRoute struct {
	ID, BudgetClass string
	Start           func(context.Context, *store.Tx, *ent.SearchIntent, *ent.ItemSlot, time.Time) (searchID, dropReason string, err error)
}

type BacklogCandidates func(context.Context, *ent.Client, backlog.Rule, time.Time) (backlog.Set, error)
type BacklogChange func(context.Context, *store.Tx, *identity.AuditSink, int64, string, string) error
type MovieSearch interface {
	StartAutomaticSearch(context.Context, *store.Tx, *ent.SearchIntent, *ent.ItemSlot, time.Time) (string, string, error)
	StartBacklogSearch(context.Context, *store.Tx, *ent.SearchIntent, *ent.ItemSlot, time.Time) (string, string, error)
}

type TVSearch interface {
	StartQueuedSearch(context.Context, *store.Tx, *ent.SearchIntent, *ent.ItemSlot, time.Time) (string, string, error)
}

func (app *Service) ConfigureSearchQueue(candidates BacklogCandidates, changed BacklogChange, movie MovieSearch, tv TVSearch) {
	app.backlogCandidates = candidates
	app.backlogChanged = changed
	app.dispatchRoutes = []DispatchRoute{
		{ID: "movie:automatic", BudgetClass: "automatic", Start: movie.StartAutomaticSearch},
		{ID: "movie:backlog", BudgetClass: "backlog", Start: movie.StartBacklogSearch},
		{ID: "tv:automatic", BudgetClass: "automatic", Start: tv.StartQueuedSearch},
		{ID: "tv:backlog", BudgetClass: "backlog", Start: tv.StartQueuedSearch},
	}
}

func (app *Service) routeSearch(it *ent.Item, lane searchintent.Lane) DispatchRoute {
	automatic, backlog := app.dispatchRoutes[0], app.dispatchRoutes[1]
	if it.Kind == item.KindEpisode {
		automatic, backlog = app.dispatchRoutes[2], app.dispatchRoutes[3]
	}
	if lane == searchintent.LaneBacklog {
		return backlog
	}
	return automatic
}

func (app *Service) SetBudgetForTest(available BudgetFunc) { app.budgetOverride = available }

func BacklogRuleKind() schedule.Kind {
	return schedule.Kind{Name: BacklogRuleArgs{}.Kind(), MinInterval: time.Minute, UniqueOpts: IndexerPendingUnique()}
}

func SearchQueueDispatchKind() schedule.Kind {
	return schedule.Kind{Name: SearchQueueDispatchArgs{}.Kind(), UniqueOpts: IndexerPendingUnique()}
}

func SearchQueueDispatchSchedule() schedule.Def {
	return schedule.Def{Key: SearchQueueDispatchKey, Kind: SearchQueueDispatchArgs{}.Kind(), SpecKind: schedule.Interval,
		Spec: time.Minute.String(), Overlap: schedule.Skip, RunOnStart: true}
}

func (app *Service) RegisterSearchQueue(r *registry.Registrar) error {
	rule, dispatch := BacklogRuleKind(), SearchQueueDispatchKind()
	return errors.Join(
		registry.Job(r, &backlogRuleWorker{app: app}, registry.JobOptions{Schedule: &rule}),
		registry.Job(r, &searchQueueDispatchWorker{app: app}, registry.JobOptions{Schedule: &dispatch}),
	)
}
