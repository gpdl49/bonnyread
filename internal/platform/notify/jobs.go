package notify

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riversqlite"
)

type routeArgs struct {
	Event  contract.Envelope `json:"event"`
	Source contract.Source   `json:"source"`
}

func (routeArgs) Kind() string { return "event:notify.route" }

type deliverArgs struct {
	ID    int       `json:"id" river:"unique"`
	Route routeArgs `json:"route"`
}

func (deliverArgs) Kind() string { return "notify.deliver" }

type routeWorker struct {
	river.WorkerDefaults[routeArgs]
	service *Service
}

func complete[T river.JobArgs](ctx context.Context, s *Service, job *river.Job[T], work func(*store.Tx) error) error {
	return s.db.Transact(ctx, func(tx *store.Tx) error {
		if err := s.db.CheckAttempt(ctx, tx, job.JobRow); err != nil {
			return err
		}
		if work != nil {
			if err := work(tx); err != nil {
				return err
			}
		}
		_, err := river.JobCompleteTx[*riversqlite.Driver](ctx, tx.SQL, job)
		return err
	})
}

func (w *routeWorker) Work(ctx context.Context, job *river.Job[routeArgs]) error {
	s := w.service
	if !s.now().Before(job.Args.Event.Time.Add(maxAge)) {
		return complete(ctx, s, job, nil)
	}
	return complete(ctx, s, job, func(tx *store.Tx) error {
		targets, err := tx.Catalog.NotificationTarget.Query().
			Where(notificationtarget.Enabled(true), notificationtarget.ImplNEQ(notificationtarget.ImplAlertmanager)).
			WithSubscriptions().All(ctx)
		if err != nil {
			return err
		}
		for _, target := range targets {
			match, err := s.matches(ctx, tx.Catalog, target, job.Args)
			if err != nil {
				return err
			}
			if match {
				if err := s.enqueue(ctx, tx, target, job.Args); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (s *Service) matches(ctx context.Context, catalog *ent.Client, target *ent.NotificationTarget, args routeArgs) (bool, error) {
	if !target.Enabled || target.ID == args.Source.SuppressTarget {
		return false, nil
	}
	if args.Source.RefreshOnly && !IsRefreshDriver(target.Impl) {
		return false, nil
	}
	if args.Event.Type == contract.RequestAvailable && (target.OwnerUserID == "" || target.OwnerUserID != args.Source.OwnerID) {
		return false, nil
	}
	match := slices.ContainsFunc(target.Edges.Subscriptions, func(sub *ent.NotificationSubscription) bool {
		return contract.MatchPattern(sub.EventPattern, args.Event.Type) && sub.Filter.Matches(args.Source, target.OwnerUserID)
	})
	if !match || target.OwnerUserID == "" {
		return match, nil
	}
	kind, ok := lookupEvent(args.Event.Type)
	if !ok || s.CanReceive == nil || (kind.Admin && args.Event.Actor.Type == "user" && args.Event.Actor.ID == target.OwnerUserID) {
		return false, nil
	}
	return s.CanReceive(ctx, catalog, target.OwnerUserID, kind, args.Source)
}

func newDeliveryID() (string, error) {
	id, err := uuid.NewV7()
	return id.String(), err
}

func createDelivery(ctx context.Context, catalog *ent.Client, target, id string, event contract.Envelope, test bool, now time.Time) (*ent.NotificationDelivery, error) {
	return catalog.NotificationDelivery.Create().SetTargetID(target).SetEventID(event.ID).
		SetEventType(event.Type).SetDeliveryID(id).SetTest(test).SetUpdatedAt(now).Save(ctx)
}

func (s *Service) enqueue(ctx context.Context, tx *store.Tx, target *ent.NotificationTarget, args routeArgs) error {
	exists, err := tx.Catalog.NotificationDelivery.Query().
		Where(notificationdelivery.TargetID(target.ID), notificationdelivery.EventID(args.Event.ID)).Exist(ctx)
	if err != nil || exists {
		return err
	}
	var refresh []contract.RefreshPath
	opts := &river.InsertOpts{Queue: Queue, UniqueOpts: river.UniqueOpts{ByArgs: true}}
	if IsRefreshDriver(target.Impl) {
		// A refresh goes out only for changes on disk, after the debounce
		// (IMP-078).
		if refresh, err = RefreshPaths(ctx, tx.Catalog, args.Event); err != nil || len(refresh) == 0 {
			return err
		}
		opts.ScheduledAt = s.now().Add(s.refreshDebounce())
	}
	id, err := newDeliveryID()
	if err != nil {
		return err
	}
	create := tx.Catalog.NotificationDelivery.Create().SetTargetID(target.ID).SetEventID(args.Event.ID).
		SetEventType(args.Event.Type).SetDeliveryID(id).SetUpdatedAt(s.now().UTC())
	if refresh != nil {
		create.SetRefresh(refresh)
	}
	row, err := create.Save(ctx)
	if err != nil {
		return err
	}
	if target.Impl == notificationtarget.ImplScript {
		opts.Queue = ScriptQueue
	}
	_, err = s.db.Queue.InsertTx(ctx, tx.SQL, deliverArgs{ID: row.ID, Route: args}, opts)
	return err
}

var targetBackoff = [...]time.Duration{
	0, time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, time.Hour,
	3 * time.Hour, 6 * time.Hour, 12 * time.Hour, 24 * time.Hour,
}

type deliverWorker struct {
	river.WorkerDefaults[deliverArgs]
	service *Service
}

func (*deliverWorker) Timeout(job *river.Job[deliverArgs]) time.Duration {
	if job.Queue == ScriptQueue {
		return 70 * time.Second
	}
	return 20 * time.Second
}

func (w *deliverWorker) Work(ctx context.Context, job *river.Job[deliverArgs]) error {
	s := w.service
	row, err := s.db.Catalog.NotificationDelivery.Get(ctx, job.Args.ID)
	if ent.IsNotFound(err) || (err == nil && row.FinishedAt != nil) {
		return nil
	}
	if err != nil {
		return err
	}
	unlock, err := s.LockTarget(ctx, row.TargetID)
	if err != nil {
		return err
	}
	defer unlock()

	target, err := getTarget(ctx, s.db.Catalog, row.TargetID)
	if ent.IsNotFound(err) {
		return nil // cascade deleted this delivery
	}
	if err != nil {
		return err
	}
	var keys *jobkey.Ring
	if IsRefreshDriver(target.Impl) && s.db.IsPostgres() {
		keys, ctx = jobkey.NewRing(ctx, s.db.State.DB, jobkey.Holder(s.NodeID, job.ID, job.Attempt))
		defer keys.Close(ctx)
		acquired, err := keys.TryAcquire(ctx, "notify:refresh:"+target.ID, 1)
		if err != nil {
			return err
		}
		if !acquired {
			return river.JobSnooze(time.Second)
		}
		target, err = getTarget(ctx, s.db.Catalog, row.TargetID)
		if ent.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	// A sibling job may have finished this row in its batch while this job
	// was waiting for the target lock.
	row, err = s.db.Catalog.NotificationDelivery.Get(ctx, job.Args.ID)
	if ent.IsNotFound(err) || (err == nil && row.FinishedAt != nil) {
		return nil
	}
	if err != nil {
		return err
	}
	now := s.now().UTC()
	deadline := job.Args.Route.Event.Time.Add(maxAge)
	allowed := target.Enabled
	if target.Impl != notificationtarget.ImplAlertmanager {
		allowed, err = s.matches(ctx, s.db.Catalog, target, job.Args.Route)
		if err != nil {
			return err
		}
	}
	var result outcome
	var issue string
	var batch []int
	switch {
	case !allowed:
		result = outcome{status: notificationdelivery.StatusSkipped, failure: "target_unavailable"}
	case !now.Before(deadline):
		result = outcome{status: notificationdelivery.StatusDropped, failure: "delivery_expired"}
		issue = "platform.target_backoff"
	case target.DisabledUntil != nil && now.Before(*target.DisabledUntil):
		return river.JobSnooze(min(target.DisabledUntil.Sub(now), deadline.Sub(now)))
	case IsRefreshDriver(target.Impl):
		result, batch, err = s.deliverRefresh(ctx, target, row)
		if err != nil {
			return err
		}
	default:
		result, err = s.send(ctx, target, row.DeliveryID, job.Args.Route.Event, false)
		if result.failure == "scripts_disabled" {
			issue = "platform.notification_scripts_disabled"
		}
		if err != nil {
			return err
		}
	}

	var snooze time.Duration
	if result.status == notificationdelivery.StatusRetrying {
		failures := min(target.Failures+1, math.MaxInt32)
		until := now.Add(targetBackoff[min(failures, len(targetBackoff)-1)])
		snooze = min(until.Sub(now), deadline.Sub(now))
		err = s.db.Transact(ctx, func(tx *store.Tx) error {
			if err := s.db.CheckAttempt(ctx, tx, job.JobRow); err != nil {
				return err
			}
			if err := keys.Check(ctx, tx.SQL); err != nil {
				return err
			}
			return s.record(ctx, tx, target, row, result, issue, now, &until)
		})
		if err != nil {
			return err
		}
		return river.JobSnooze(snooze)
	}
	return complete(ctx, s, job, func(tx *store.Tx) error {
		if err := keys.Check(ctx, tx.SQL); err != nil {
			return err
		}
		if err := s.record(ctx, tx, target, row, result, issue, now, nil); err != nil {
			return err
		}
		// The batch went out with this delivery: close the others it
		// carried, whose own jobs then find them finished.
		if len(batch) == 0 {
			return nil
		}
		update := tx.Catalog.NotificationDelivery.Update().Where(notificationdelivery.IDIn(batch...), notificationdelivery.FinishedAtIsNil()).
			SetStatus(result.status).SetError(result.failure).SetUpdatedAt(now).SetFinishedAt(now)
		if result.httpStatus != 0 {
			update.SetHTTPStatus(result.httpStatus)
		}
		return update.Exec(ctx)
	})
}

// deliverRefresh runs when the first pending delivery's debounce ends and
// sends the refresh of every pending delivery of the target, this one
// included, so changes made during the debounce go out together. It returns
// the other deliveries it covered; a failed batch leaves them to their own
// jobs.
func (s *Service) deliverRefresh(ctx context.Context, target *ent.NotificationTarget, row *ent.NotificationDelivery) (outcome, []int, error) {
	pending, err := s.db.Catalog.NotificationDelivery.Query().Where(notificationdelivery.TargetID(target.ID),
		notificationdelivery.FinishedAtIsNil(), notificationdelivery.Test(false), notificationdelivery.IDNEQ(row.ID)).Order(ent.Asc(notificationdelivery.FieldID)).Limit(500).All(ctx)
	if err != nil {
		return outcome{}, nil, err
	}
	changes := slices.Clone(row.Refresh)
	var batch []int
	for _, other := range pending {
		if len(other.Refresh) > 0 {
			changes = append(changes, other.Refresh...)
			batch = append(batch, other.ID)
		}
	}
	result, err := s.sendRefresh(ctx, target, changes, false)
	if err != nil || (result.status != notificationdelivery.StatusSent && result.status != notificationdelivery.StatusSkipped) {
		return result, nil, err
	}
	return result, batch, nil
}

func getTarget(ctx context.Context, catalog *ent.Client, id string) (*ent.NotificationTarget, error) {
	return catalog.NotificationTarget.Query().Where(notificationtarget.ID(id)).WithSubscriptions().Only(ctx)
}

func (s *Service) record(ctx context.Context, tx *store.Tx, target *ent.NotificationTarget, row *ent.NotificationDelivery, result outcome, issue string, now time.Time, retryAt *time.Time) error {
	update := tx.Catalog.NotificationDelivery.UpdateOneID(row.ID).
		SetStatus(result.status).SetError(result.failure).SetUpdatedAt(now)
	if result.attempted {
		update.AddAttempt(1).SetOutput(result.output)
	}
	if result.httpStatus != 0 {
		update.SetHTTPStatus(result.httpStatus)
	}
	if retryAt == nil {
		update.SetFinishedAt(now)
	}
	if err := update.Exec(ctx); err != nil {
		if ent.IsNotFound(err) {
			return nil // a concurrent delete removed the target and history
		}
		return err
	}
	if !row.Test || result.gone {
		change := tx.Catalog.NotificationTarget.Update().Where(notificationtarget.ID(target.ID), notificationtarget.Version(target.Version)).
			AddVersion(1)
		switch {
		case result.gone:
			change.SetEnabled(false).SetLastError(result.failure).ClearDisabledUntil()
			issue = "platform.notification_target_gone"
		case retryAt != nil:
			change.AddFailures(1).SetDisabledUntil(*retryAt).SetLastError(result.failure)
		case result.status == notificationdelivery.StatusSent:
			change.Where(notificationtarget.Or(notificationtarget.FailuresGT(0),
				notificationtarget.DisabledUntilNotNil(), notificationtarget.LastErrorNEQ(""))).
				SetFailures(0).ClearDisabledUntil().SetLastError("")
		case issue != "":
			change.SetLastError(result.failure)
		}
		if result.gone || retryAt != nil || result.status == notificationdelivery.StatusSent || issue != "" {
			changed, err := change.Save(ctx)
			if err != nil {
				return err
			}
			if changed != 0 && (issue != "" || result.status == notificationdelivery.StatusSent) {
				if err := s.targetIssue(ctx, tx, target.ID, issue, now); err != nil {
					return err
				}
			}
		}
	}
	if retryAt != nil {
		return nil
	}
	_, err := pruneHistory(ctx, tx.Catalog, target.ID, now)
	return err
}

// PruneAllDeliveries runs delivery history retention for every target (PLT-081,
// PLT-108).
func PruneAllDeliveries(ctx context.Context, catalog *ent.Client, now time.Time) (int, error) {
	ids, err := catalog.NotificationTarget.Query().IDs(ctx)
	if err != nil {
		return 0, err
	}
	var deleted int
	for _, id := range ids {
		n, err := pruneHistory(ctx, catalog, id, now)
		if err != nil {
			return deleted, err
		}
		deleted += n
	}
	return deleted, nil
}

func RecentFinishedDeliveries(ctx context.Context, catalog *ent.Client, target string) ([]int, error) {
	return catalog.NotificationDelivery.Query().
		Where(notificationdelivery.TargetID(target), notificationdelivery.FinishedAtNotNil()).
		Order(ent.Desc(notificationdelivery.FieldFinishedAt, notificationdelivery.FieldID)).
		Limit(50).IDs(ctx)
}

func pruneHistory(ctx context.Context, catalog *ent.Client, target string, now time.Time) (int, error) {
	keep, err := RecentFinishedDeliveries(ctx, catalog, target)
	if err != nil || len(keep) < 50 {
		return 0, err
	}
	// Keep deduplication markers for the maximum age of a routable event,
	// even when more than 50 newer deliveries have displaced the history.
	return catalog.NotificationDelivery.Delete().Where(notificationdelivery.TargetID(target),
		notificationdelivery.FinishedAtLT(now.Add(-maxAge)), notificationdelivery.IDNotIn(keep...)).Exec(ctx)
}

func (s *Service) RouteWorker() river.Worker[routeArgs]     { return &routeWorker{service: s} }
func (s *Service) DeliverWorker() river.Worker[deliverArgs] { return &deliverWorker{service: s} }
func (s *Service) AlertsWorker() river.Worker[alertsArgs]   { return &alertsWorker{service: s} }

func (s *Service) RegisterWorkers(workers *river.Workers) {
	river.AddWorker(workers, s.RouteWorker())
	river.AddWorker(workers, s.DeliverWorker())
	river.AddWorker(workers, s.AlertsWorker())
}
