package notify

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationjobfailure"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

const alertsTick = "alerts.tick"

type alertsArgs struct{}

func (alertsArgs) Kind() string { return alertsTick }

type alertsWorker struct {
	river.WorkerDefaults[alertsArgs]
	service *Service
}

// AlertsKind is the minute tick that evaluates alert rules; the platform
// scheduler enqueues it on Queue (PLT-046).
const AlertsKind = alertsTick

// AlertsUnique keeps one alerts tick pending or running at a time.
func AlertsUnique() river.UniqueOpts {
	return river.UniqueOpts{ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending,
		rivertype.JobStateRunning, rivertype.JobStateScheduled, rivertype.JobStateRetryable}}
}

func (w *alertsWorker) Work(ctx context.Context, job *river.Job[alertsArgs]) error {
	s := w.service
	now := s.now().UTC()
	return complete(ctx, s, job, func(tx *store.Tx) error {
		if err := s.publishFailures(ctx, tx, now); err != nil {
			return err
		}
		targets, err := tx.Catalog.NotificationTarget.Query().Where(
			notificationtarget.ImplEQ(notificationtarget.ImplAlertmanager), notificationtarget.Enabled(true),
			notificationtarget.Or(notificationtarget.DisabledUntilIsNil(), notificationtarget.DisabledUntilLTE(now)),
		).All(ctx)
		if err != nil {
			return err
		}
		for _, target := range targets {
			pending, err := tx.Catalog.NotificationDelivery.Query().Where(
				notificationdelivery.TargetID(target.ID), notificationdelivery.FinishedAtIsNil(),
				notificationdelivery.Test(false),
			).Exist(ctx)
			if err != nil {
				return err
			}
			if pending {
				continue
			}
			active, err := s.alerts(ctx, tx.Catalog, string(target.MinSeverity), now)
			if err != nil {
				return err
			}
			if len(active) == 0 {
				continue
			}
			source := contract.Source{
				Actor:   contract.Actor{Type: "schedule", ID: alertsTick},
				Subject: contract.Subject{Kind: "notification_target", ID: target.ID},
				Data:    json.RawMessage(`{}`),
			}
			event := contract.NewEnvelope(alertsTick, s.Instance, source, now)
			if err := s.enqueue(ctx, tx, target, routeArgs{Event: event, Source: source}); err != nil {
				return err
			}
		}
		return nil
	})
}

// River owns finalization. Read discarded user-facing jobs durably and
// record publication in the same transaction as the application outbox.
func (s *Service) publishFailures(ctx context.Context, tx *store.Tx, now time.Time) error {
	cutoff := now.Add(-maxAge)
	where := "julianday(finalized_at) >= julianday(@cutoff)"
	var at any = cutoff.Format(time.RFC3339Nano)
	if tx.IsPostgres() {
		where = "finalized_at >= @cutoff"
		at = cutoff
	}
	jobs, err := s.db.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().First(100).
		Kinds(slices.AppendSeq([]string{"first_live"}, maps.Keys(s.OnDiscard))...).States(rivertype.JobStateDiscarded).
		Where(where, river.NamedArgs{"cutoff": at}).
		Where("NOT EXISTS (SELECT 1 FROM notification_job_failures WHERE notification_job_failures.id = river_job.id)"))
	if err != nil {
		return err
	}
	for _, job := range jobs.Jobs {
		if err := tx.Catalog.NotificationJobFailure.Create().SetID(job.ID).SetFinalizedAt(*job.FinalizedAt).Exec(ctx); err != nil {
			return err
		}
		if publish := s.OnDiscard[job.Kind]; publish != nil {
			if err := publish(ctx, tx, job); err != nil {
				return err
			}
			continue
		}
		var args struct {
			Action    string `json:"action"`
			Requester string `json:"requester"`
		}
		if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
			return err
		}
		id := strconv.FormatInt(job.ID, 10)
		data, err := json.Marshal(map[string]any{"jobId": id, "action": args.Action, "attempts": job.Attempt})
		if err != nil {
			return err
		}
		actor := contract.Actor{Type: "system", ID: job.Kind}
		if args.Requester != "" {
			actor = contract.Actor{Type: "user", ID: args.Requester}
		}
		if err := tx.Publish(ctx, "jobs", contract.JobFailed, contract.Source{
			Actor: actor, Subject: contract.Subject{Kind: "job", ID: id},
			OwnerID: args.Requester, Data: data, Severity: "error",
		}); err != nil {
			return err
		}
	}
	_, err = tx.Catalog.NotificationJobFailure.Delete().Where(notificationjobfailure.FinalizedAtLT(cutoff)).Exec(ctx)
	return err
}

type alert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
	EndsAt      time.Time         `json:"endsAt"`
}

func (s *Service) alerts(ctx context.Context, catalog *ent.Client, threshold string, now time.Time) ([]alert, error) {
	rows, err := catalog.HealthIssue.Query().Where(
		healthissue.Or(healthissue.ResolvedAtIsNil(), healthissue.ResolvedAtGTE(now.Add(-5*time.Minute))),
	).Order(ent.Asc(healthissue.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	alerts := make([]alert, 0, len(rows))
	for _, row := range rows {
		if contract.SeverityRank(string(row.Severity)) < contract.SeverityRank(threshold) {
			continue
		}
		instance := s.NodeID
		if row.NodeID != "" {
			instance = row.NodeID
		}
		endsAt := now.Add(4 * time.Minute)
		if row.ResolvedAt != nil {
			endsAt = now
		}
		alerts = append(alerts, alert{
			Labels: map[string]string{"alertname": row.Code, "severity": string(row.Severity),
				"check": row.CheckID, "subject": row.Subject, "instance": instance},
			Annotations: map[string]string{"summary": row.Code, "description": row.Subject, "docs_url": row.DocsURL},
			StartsAt:    row.FirstSeen.UTC(), EndsAt: endsAt,
		})
	}
	return alerts, nil
}

func (s *Service) sendAlerts(ctx context.Context, target *ent.NotificationTarget, test bool) (outcome, error) {
	now := s.now().UTC()
	var alerts []alert
	if test {
		alerts = []alert{{
			Labels: map[string]string{"alertname": "BonnyreadNotificationTest", "severity": string(target.MinSeverity),
				"check": alertsTick, "subject": target.ID, "instance": s.NodeID},
			Annotations: map[string]string{"summary": "Bonnyread notification test", "description": "Test delivery", "docs_url": health.DocsURL("notifications")},
			StartsAt:    now, EndsAt: now.Add(time.Minute),
		}}
	} else {
		var err error
		alerts, err = s.alerts(ctx, s.db.Catalog, string(target.MinSeverity), now)
		if err != nil {
			return outcome{}, err
		}
		if len(alerts) == 0 {
			return outcome{status: notificationdelivery.StatusSkipped}, nil
		}
	}
	payload, err := json.Marshal(alerts)
	if err != nil {
		return outcome{}, err
	}
	headers := http.Header{}
	if test {
		headers.Set("X-Bonnyread-Test", "true")
	}
	results := make([]outcome, len(target.Urls))
	errs := make([]error, len(target.Urls))
	var requests sync.WaitGroup
	for i, raw := range target.Urls {
		requests.Go(func() {
			u, err := url.Parse(raw)
			if err != nil {
				results[i] = outcome{status: notificationdelivery.StatusFailed, failure: "target_url_invalid"}
				return
			}
			if !strings.HasSuffix(u.Path, "/api/v2/alerts") {
				u = u.JoinPath("api", "v2", "alerts")
			}
			results[i], errs[i] = s.post(ctx, target.ProxyID, u.String(), payload, headers)
		})
	}
	requests.Wait()
	for _, err := range errs {
		if err != nil {
			return outcome{}, err
		}
	}
	for _, result := range results {
		if result.status != notificationdelivery.StatusSent {
			return result, nil
		}
	}
	return outcome{status: notificationdelivery.StatusSent, attempted: true, httpStatus: http.StatusOK}, nil
}
