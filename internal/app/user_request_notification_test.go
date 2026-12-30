package app

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
)

type tickArgs struct{}

func (tickArgs) Kind() string { return "alerts.tick" }

// tick looks for discarded jobs, as the schedule does every minute.
func (h *fulfilHarness) tick() {
	h.t.Helper()
	res, err := h.core.store.Queue.Insert(h.t.Context(), tickArgs{}, &river.InsertOpts{Queue: notify.Queue})
	h.must(err)
	h.await(res.Job.ID, nil, rivertype.JobStateCompleted)
}

// failures returns the reasons that were published for a request, and checks
// that the events say nothing else about it.
func (h *fulfilHarness) failures(id int64) []string {
	h.t.Helper()
	reasons := []string{}
	for _, row := range h.catalog().Event.Query().Where(event.TypeEQ(contract.RequestFulfilmentFailed)).Order(ent.Asc(event.FieldID)).AllX(h.t.Context()) {
		var source contract.Source
		h.must(json.Unmarshal(row.Data, &source))
		if source.Subject.ID != strconv.FormatInt(id, 10) {
			continue
		}
		var data map[string]string
		h.must(json.Unmarshal(source.Data, &data))
		reason := gen.RequestFulfilmentReason(data["reason"])
		if len(data) != 3 || data["requestId"] != source.Subject.ID || data["state"] != string(requestpolicy.FulfilmentState(model.RequestFulfilmentReason(reason))) || source.Subject.Kind != "request" ||
			source.Subject.Slot != tv.MonitoringSlotID || source.OwnerID != "alice" || source.Actor != (contract.Actor{Type: "system", ID: "request_fulfil"}) {
			h.t.Fatalf("event: %s", row.Data)
		}
		for _, private := range []string{h.library, tv.MonitoringRootID, "Series ", "follows"} {
			if strings.Contains(string(row.Data), private) {
				h.t.Fatalf("event names %q: %s", private, row.Data)
			}
		}
		reasons = append(reasons, string(reason))
	}
	return reasons
}

func (h *fulfilHarness) notified(id int64, want ...string) {
	h.t.Helper()
	if got := h.failures(id); !slices.Equal(got, append([]string{}, want...)) {
		h.t.Fatalf("request %d published %v, want %v", id, got, want)
	}
}

func TestRequestFulfilmentNotification(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		h := newFulfilHarness(t, config)
		c := h.catalog()
		h.start()
		conflict := func(season int64) *ent.Follow {
			return c.Follow.Create().SetEntityID(season).SetSlotDefinitionID(tv.MonitoringSlotID).SetAdmission("all").SetMonitor("none").SetSearchOnAdd(false).SaveX(ctx)
		}

		// Waiting for storage or metadata publishes nothing.
		one := h.ingest()
		job := h.deferred(one[1])
		id := jobRequest(t, job)
		h.offline()
		job = h.run(job, rivertype.JobStateScheduled)
		h.online()
		c.Entity.UpdateOneID(one[1]).SetCatalogState(entity.CatalogStateStub).ExecX(ctx)
		job = h.run(job, rivertype.JobStateScheduled)
		h.reports(id, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonMetadataIncomplete)
		c.Entity.UpdateOneID(one[1]).SetCatalogState(entity.CatalogStateComplete).ExecX(ctx)
		h.notified(id)

		// The event, its route and the job's record of it commit together.
		follow := conflict(one[1])
		publish := h.core.store.OnPublish
		h.stop()
		h.core.store.OnPublish = func(ctx context.Context, tx *store.Tx, row *ent.Event) error {
			return errors.Join(publish(ctx, tx, row), errors.New("synthetic outbox failure"))
		}
		h.sql("UPDATE river_job SET state = 'running', attempt = attempt + 1, attempted_at = CURRENT_TIMESTAMP WHERE id = ?", job.ID)
		running, err := h.core.store.Queue.JobGet(ctx, job.ID)
		h.must(err)
		if err := h.core.requests.NotifyBlockedFulfilment(ctx, running, id, model.RequestFulfilmentReasonMonitoringConflict); err == nil {
			t.Fatal("expected the outbox failure")
		}
		h.notified(id)
		if stored, err := h.core.store.Queue.JobGet(ctx, job.ID); err != nil || requestpolicy.FulfilmentNotified(stored) {
			t.Fatalf("a rolled back event was recorded: %v", err)
		}
		h.core.store.OnPublish = publish
		// A worker that lost its job publishes nothing.
		stale := *running
		stale.Attempt--
		if err := h.core.requests.NotifyBlockedFulfilment(ctx, &stale, id, model.RequestFulfilmentReasonMonitoringConflict); !errors.Is(err, store.ErrStaleClaim) {
			t.Fatalf("stale worker: %v", err)
		}
		h.notified(id)
		// A crash after the commit does not repeat the event.
		h.must(h.core.requests.NotifyBlockedFulfilment(ctx, running, id, model.RequestFulfilmentReasonMonitoringConflict))
		h.notified(id, "monitoring_conflict")
		h.sql("UPDATE river_job SET state = 'scheduled' WHERE id = ?", job.ID)
		h.reopen()
		c = h.catalog()
		h.start()
		job = h.run(job, rivertype.JobStateScheduled)
		h.reports(id, gen.RequestFulfilmentBlocked, gen.RequestFulfilmentReasonMonitoringConflict)
		// Neither do later checks, a wait in between, or another reason.
		h.offline()
		job = h.run(job, rivertype.JobStateScheduled)
		h.reports(id, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonStorageUnavailable)
		h.online()
		c.Entity.UpdateOneID(one[1]).SetCatalogState(entity.CatalogStateTombstoned).ExecX(ctx)
		job = h.run(job, rivertype.JobStateScheduled)
		h.reports(id, gen.RequestFulfilmentBlocked, gen.RequestFulfilmentReasonCatalogRemoved)
		h.notified(id, "monitoring_conflict")
		c.Entity.UpdateOneID(one[1]).SetCatalogState(entity.CatalogStateComplete).ExecX(ctx)
		c.Follow.DeleteOneID(follow.ID).ExecX(ctx)
		h.run(job, rivertype.JobStateCompleted)
		h.tick()
		h.notified(id, "monitoring_conflict")

		// The worker itself publishes a blocked request once.
		two := h.ingest()
		job = h.deferred(two[1])
		id = jobRequest(t, job)
		follow = conflict(two[1])
		for range 3 {
			job = h.run(job, rivertype.JobStateScheduled)
		}
		h.notified(id, "monitoring_conflict")
		// River gives the job up after its last attempt. Its error is not published.
		c.Follow.DeleteOneID(follow.ID).ExecX(ctx)
		h.sql("ALTER TABLE follows RENAME TO follows_away")
		h.sql("UPDATE river_job SET attempt = max_attempts - 1 WHERE id = ?", job.ID)
		job = h.run(job, rivertype.JobStateDiscarded)
		h.sql("ALTER TABLE follows_away RENAME TO follows")
		if len(job.Errors) != 1 || !strings.Contains(job.Errors[0].Error, "follows") {
			t.Fatalf("discarded job: %+v", job)
		}
		h.tick()
		h.tick()
		h.notified(id, "monitoring_conflict", "job_discarded")
		// The replacement succeeds quietly.
		_, err = h.retry(h.mod, id, "retry-two", h.read(id).ETag)
		h.must(err)
		h.tick()
		jobs := h.jobs(id)
		h.run(jobs[len(jobs)-1], rivertype.JobStateCompleted)
		h.tick()
		h.notified(id, "monitoring_conflict", "job_discarded")

		// Nothing is published for a job that was replaced or whose request was
		// withdrawn before the next look, nor later. A replacement counts anew.
		three := h.ingest()
		id, job = h.stopped(three[1])
		_, err = h.retry(h.mod, id, "retry-three", h.read(id).ETag)
		h.must(err)
		h.tick()
		h.notified(id)
		for _, replacement := range h.jobs(id) {
			if replacement.ID != job.ID {
				h.discard(replacement.ID)
			}
		}
		h.tick()
		h.notified(id, "job_discarded")
		withdrawn, _ := h.stopped(three[2])
		h.must(h.withdraw(withdrawn))
		h.tick()
		h.notified(withdrawn)

		// A withdrawal also beats a job that would find the request blocked.
		four := h.ingest()
		job = h.deferred(four[1])
		id = jobRequest(t, job)
		conflict(four[1])
		h.must(h.withdraw(id))
		h.run(job, rivertype.JobStateCancelled)
		h.notified(id)
		h.stop()
	})
}

func TestStagedNotificationIsNotListed(t *testing.T) {
	kind, ok := contract.Lookup(contract.RequestFulfilmentFailed)
	if !ok || kind.Admin || kind.Permission != "request:read" {
		t.Fatalf("staged type: %+v", kind)
	}
	list, err := (&App{}).ListNotificationEventTypes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	templates, err := (&App{}).ListNotificationTemplates(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range list.Items {
		if string(item.Id) == kind.ID || string(item.Id) == contract.RequestAvailable {
			t.Fatal("the event catalog lists a staged type")
		}
	}
	for _, item := range templates.Items {
		if item.EventType == kind.ID || item.EventType == contract.RequestAvailable {
			t.Fatal("the template catalog lists a staged type")
		}
	}
	// Only the staged request server's catalogs list it.
	stagedList, err := (&App{}).ListStagedNotificationEventTypes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stagedTemplates, err := (&App{}).ListStagedNotificationTemplates(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// The request and issue types follow the published ones (DOM-115, DOM-117).
	if len(stagedList.Items) != len(list.Items)+10 || string(stagedList.Items[len(list.Items)].Id) != kind.ID ||
		stagedList.Items[len(list.Items)].Audience != "media" {
		t.Fatalf("staged event catalog: %+v", stagedList.Items)
	}
	if len(stagedTemplates.Items) != len(templates.Items)+10 || stagedTemplates.Items[len(templates.Items)].EventType != kind.ID {
		t.Fatalf("staged template catalog: %+v", stagedTemplates.Items)
	}
	if !slices.ContainsFunc(stagedList.Items, func(item gen.NotificationEventType) bool {
		return string(item.Id) == contract.RequestAvailable && item.DataSchema == "#/components/schemas/NotificationRequestAvailabilityData"
	}) || !slices.ContainsFunc(stagedTemplates.Items, func(item gen.NotificationTemplateDefault) bool {
		return item.EventType == contract.RequestAvailable
	}) {
		t.Fatal("the staged catalogs must include the availability event and its default template")
	}
	template := notify.DefaultTemplate(kind.ID)
	if errs := notify.ValidateTemplate(template); len(errs) == 0 {
		t.Fatal("published validation accepts a staged type")
	}
	out, err := notify.Render(template, notify.SyntheticEvent(kind.ID, contract.Instance{Name: "Synthetic"}, time.Now()))
	if err != nil || !strings.Contains(out.Text, "Reason: monitoring_conflict") || !strings.Contains(out.HTML, "blocked") {
		t.Fatalf("rendered %+v: %v", out, err)
	}
}
