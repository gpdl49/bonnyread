package app

import (
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

func (h *fulfilHarness) retry(p access.Principal, id int64, key, tag string) (RequestResult, error) {
	return h.core.RetryUserRequest(httpapi.WithPrincipal(h.t.Context(), p), strconv.FormatInt(id, 10), gen.RetryUserRequestParams{IdempotencyKey: key, IfMatch: tag})
}

func (h *fulfilHarness) sql(query string, args ...any) {
	h.t.Helper()
	_, err := h.core.store.State.DB.ExecContext(h.t.Context(), store.Bind(h.core.store.IsPostgres(), query), args...)
	h.must(err)
}

func (h *fulfilHarness) discard(job int64) {
	h.t.Helper()
	h.sql("UPDATE river_job SET state = 'discarded', attempt = max_attempts, finalized_at = CURRENT_TIMESTAMP WHERE id = ?", job)
}

// stopped returns an approved request whose job was discarded.
func (h *fulfilHarness) stopped(target int64) (int64, *rivertype.JobRow) {
	h.t.Helper()
	job := h.deferred(target)
	h.discard(job.ID)
	id := jobRequest(h.t, job)
	h.reports(id, gen.RequestFulfilmentStopped, gen.RequestFulfilmentReasonJobDiscarded)
	return id, job
}

// notRetried checks that a retry is refused and leaves no trace.
func (h *fulfilHarness) notRetried(p access.Principal, id int64, code string) {
	h.t.Helper()
	before, effects, jobs := h.row(id), h.effects(), len(h.jobs(id))
	h.keys++
	if _, err := h.retry(p, id, fmt.Sprint("refused-", h.keys), h.read(id).ETag); requestProblemCode(h.t, err) != code {
		h.t.Fatalf("retry: %v, want %s", err, code)
	}
	h.unchanged(effects)
	if after := h.row(id); !after.UpdatedAt.Equal(before.UpdatedAt) || len(h.jobs(id)) != jobs {
		h.t.Fatalf("a refused retry left %+v and %d jobs", after, len(h.jobs(id)))
	}
}

func TestRequestRetry(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		h := newFulfilHarness(t, config)
		c := h.catalog()
		h.start()
		parallel := func(work ...func()) {
			var wg sync.WaitGroup
			for _, f := range work {
				wg.Go(f)
			}
			wg.Wait()
		}

		// Only a stopped fulfilment can be retried.
		one := h.ingest()
		pending := h.request(one[1])
		h.notRetried(h.mod, pending, "conflict")
		h.must(h.withdraw(pending))
		h.notRetried(h.mod, pending, "conflict")
		first := h.deferred(one[1])
		id := jobRequest(t, first)
		h.notRetried(h.mod, id, "conflict")
		h.discard(first.ID)

		// A failed audit rolls the job and the version back.
		stoppedTag, before, effects := h.read(id).ETag, h.row(id), h.effects()
		broken := h.mod
		broken.CredentialKind = "invalid"
		if _, err := h.retry(broken, id, "race-0", stoppedTag); err == nil {
			t.Fatal("expected a failed audit")
		}
		if len(h.jobs(id)) != 1 || h.read(id).ETag != stoppedTag {
			t.Fatal("a rolled back retry left a trace")
		}

		// Concurrent retries queue one job.
		results, errs := make([]RequestResult, 6), make([]error, 6)
		var work []func()
		for i := range results {
			work = append(work, func() { results[i], errs[i] = h.retry(h.mod, id, fmt.Sprint("race-", i), stoppedTag) })
		}
		parallel(work...)
		winner := -1
		for i, err := range errs {
			if err == nil && winner < 0 {
				winner = i
			} else if requestProblemCode(t, err) != "precondition_failed" {
				t.Fatalf("retry %d after %d: %v", i, winner, err)
			}
		}
		if winner < 0 || len(h.jobs(id)) != 2 {
			t.Fatalf("winner %d, %d jobs", winner, len(h.jobs(id)))
		}
		h.unchanged(effects)
		h.reports(id, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonQueued)
		second, err := strconv.ParseInt(*results[winner].Body.Fulfilment.JobId, 10, 64)
		h.must(err)
		after := h.row(id)
		if second == first.ID || *after.FulfilmentRootID != *before.FulfilmentRootID || *after.DecidedBy != *before.DecidedBy || !after.DecidedAt.Equal(*before.DecidedAt) ||
			*after.Preset != *before.Preset || after.QuotaUnits != before.QuotaUnits || after.IgnoreQuota != before.IgnoreQuota || after.Status != before.Status {
			t.Fatalf("retry changed %+v to %+v", before, after)
		}
		entry := c.AuditEvent.Query().Where(auditevent.OperationIDEQ("retryUserRequest"), auditevent.OutcomeEQ("ok")).OnlyX(ctx)
		if entry.ActorUserID != "mod" || entry.Diff["from"] != "job_discarded" || entry.Diff["to"] != "queued" || entry.Diff["jobId"] != strconv.FormatInt(second, 10) {
			t.Fatalf("audit: %+v", entry)
		}
		// The same submission is answered from its receipt.
		replay, err := h.retry(h.mod, id, fmt.Sprint("race-", winner), stoppedTag)
		if err != nil || !replay.Replayed || replay.ETag != results[winner].ETag || len(h.jobs(id)) != 2 {
			t.Fatalf("replay: %+v %v", replay, err)
		}

		// The replacement stops for the same reason, but the version is new.
		h.discard(second)
		h.reports(id, gen.RequestFulfilmentStopped, gen.RequestFulfilmentReasonJobDiscarded)
		if _, err := h.retry(h.mod, id, "aba", stoppedTag); requestProblemCode(t, err) != "precondition_failed" {
			t.Fatalf("retry with an earlier version: %v", err)
		}
		// An operator can revive the older job, which then is the live one.
		h.sql("UPDATE river_job SET state = 'scheduled', finalized_at = NULL, scheduled_at = ? WHERE id = ?", first.ScheduledAt.Add(time.Hour).UTC().Format("2006-01-02 15:04:05.000"), first.ID)
		h.reports(id, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonStorageUnavailable)
		h.notRetried(h.mod, id, "conflict")
		h.discard(first.ID)

		// A missing job can be replaced too. A process that still runs a
		// discarded job cannot write beside its replacement.
		dead, err := h.core.store.Queue.JobGet(ctx, second)
		h.must(err)
		h.sql("DELETE FROM river_job WHERE id = ?", first.ID)
		h.sql("DELETE FROM river_job WHERE id = ?", second)
		h.reports(id, gen.RequestFulfilmentStopped, gen.RequestFulfilmentReasonJobMissing)
		h.offline()
		third, err := h.retry(h.mod, id, "missing", h.read(id).ETag)
		h.online()
		h.must(err)
		h.reports(id, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonStorageUnavailable)
		if err := h.core.requests.FulfilWorker().Work(ctx, &river.Job[requestpolicy.FulfilArgs]{JobRow: dead, Args: requestpolicy.FulfilArgs{Version: 1, RequestID: id}}); !errors.Is(err, store.ErrStaleClaim) {
			t.Fatalf("late attempt: %v", err)
		}
		h.unchanged(effects)
		if jobs := h.jobs(id); len(jobs) != 1 || strconv.FormatInt(jobs[0].ID, 10) != *third.Body.Fulfilment.JobId {
			t.Fatalf("jobs: %+v", jobs)
		} else {
			h.run(jobs[0], rivertype.JobStateCompleted)
		}
		for i, added := range [6]int{1, 1, 2, 1, 2, 1} {
			effects[i] += added
		}
		h.unchanged(effects)
		h.notRetried(h.mod, id, "conflict") // Fulfilled.

		// A withdrawal and a retry of one version exclude each other.
		for range 3 {
			id, _ := h.stopped(h.ingest()[1])
			tag := h.read(id).ETag
			var retryErr, withdrawErr error
			parallel(func() { _, retryErr = h.retry(h.mod, id, fmt.Sprint("against-", id), tag) }, func() {
				_, withdrawErr = h.core.WithdrawUserRequest(httpapi.WithPrincipal(ctx, h.alice), strconv.FormatInt(id, 10), gen.WithdrawUserRequestParams{IdempotencyKey: fmt.Sprint("w", id), IfMatch: tag})
			})
			if (retryErr == nil) == (withdrawErr == nil) || (retryErr == nil) != (len(h.jobs(id)) == 2) {
				t.Fatalf("retry %v, withdrawal %v, %d jobs", retryErr, withdrawErr, len(h.jobs(id)))
			}
		}

		// What waiting cannot resolve is refused; stubs are waited for.
		two := h.ingest()
		id, _ = h.stopped(two[0])
		c.Entity.UpdateOneID(two[1]).SetCatalogState(entity.CatalogStateTombstoned).ExecX(ctx)
		h.notRetried(h.mod, id, "conflict")
		c.Entity.UpdateOneID(two[1]).SetCatalogState(entity.CatalogStateComplete).ExecX(ctx)
		conflict := c.Follow.Create().SetEntityID(two[2]).SetSlotDefinitionID(tv.MonitoringSlotID).SetAdmission("all").SetMonitor("none").SetSearchOnAdd(false).SaveX(ctx)
		h.notRetried(h.mod, id, "conflict")
		c.Follow.DeleteOne(conflict).ExecX(ctx)
		c.Entity.UpdateOneID(two[2]).SetCatalogState(entity.CatalogStateStub).ExecX(ctx)
		_, err = h.retry(h.mod, id, "stub", h.read(id).ETag)
		h.must(err)
		h.reports(id, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonMetadataIncomplete)

		// The series moves to a root of another group. The original root still
		// needs authority, and the retry does not follow the series.
		c.RootFolder.Create().SetID("elsewhere").SetPath(h.library + "-elsewhere").SetMediaKind("tv").SetSlotDefinitionID(tv.MonitoringSlotID).SetMarker(uuid.New()).ExecX(ctx)
		scoped := map[string]access.Principal{}
		for group, root := range map[string]string{"original": tv.MonitoringRootID, "current": "elsewhere"} {
			c.LibraryGroup.Create().SetID(group).SetName(group).SetNameFolded(group).ExecX(ctx)
			c.LibraryGroupMember.Create().SetRootFolderID(root).SetLibraryGroupID(group).ExecX(ctx)
		}
		for name, groups := range map[string][]string{"original": {"original"}, "current": {"current"}, "both": {"original", "current"}} {
			p := h.mod
			p.Assignments = append([]access.Assignment(nil), h.mod.Assignments...)
			p.Assignments[0].LibraryGroups = groups
			scoped[name] = p
		}
		placement := c.TitleSlot.Query().Where(titleslot.HasTitleWith(title.EntityIDEQ(one[0]))).OnlyX(ctx)
		id, _ = h.stopped(one[2])
		h.notRetried(scoped["current"], id, "not_found")
		c.TitleSlot.UpdateOneID(placement.ID).SetMonitored(false).ExecX(ctx)
		h.notRetried(scoped["original"], id, "conflict") // Paused.
		c.TitleSlot.UpdateOneID(placement.ID).SetMonitored(true).SetRootFolderID("elsewhere").ExecX(ctx)
		h.notRetried(scoped["original"], id, "not_found")
		h.notRetried(scoped["current"], id, "not_found")
		h.notRetried(scoped["both"], id, "conflict")
		h.notRetried(h.mod, id, "conflict")
		h.notRetried(h.alice, id, "forbidden")
		c.TitleSlot.UpdateOneID(placement.ID).SetRootFolderID(tv.MonitoringRootID).ExecX(ctx)

		// A restart queues nothing. An approver of the original root can.
		h.stop()
		h.reopen()
		h.start()
		h.reports(id, gen.RequestFulfilmentStopped, gen.RequestFulfilmentReasonJobDiscarded)
		if jobs := h.jobs(id); len(jobs) != 1 {
			t.Fatalf("%d jobs after a restart", len(jobs))
		}
		_, err = h.retry(scoped["original"], id, "scoped", h.read(id).ETag)
		h.must(err)
		h.reports(id, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonQueued)
		h.stop()
	})
}
