package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/roleassignment"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// fulfilHarness drives deferred requests through a real queue. A job's first
// run is a minute away, so tests make it available themselves.
type fulfilHarness struct {
	*identityHarness
	library string
	alice   access.Principal
	mod     access.Principal
	tvdb    int64
	keys    int
}

func newFulfilHarness(t *testing.T, database store.DatabaseConfig) *fulfilHarness {
	t.Helper()
	h := &fulfilHarness{tvdb: 800}
	h.identityHarness = openIdentityApp(t, func(config *Config) {
		config.Database = database
		h.library = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		config.TVLibraryDir = h.library
		if err := os.Mkdir(h.library, 0700); err != nil {
			t.Fatal(err)
		}
	})
	person := func(id string, role roleassignment.Role) access.Principal {
		h.catalog().User.Create().SetID(id).SetKind("human").SetUsername(id).SetUsernameFolded(id).SetRole("member").SaveX(t.Context())
		assignments, grants := access.ScopedAssignments(&ent.User{ID: id}, []*ent.RoleAssignment{{Role: role}})
		return access.Principal{UserID: id, Assignments: assignments, Grants: grants, CredentialKind: access.CredentialSession, CredentialID: "test"}
	}
	h.alice, h.mod = person("alice", "requester"), person("mod", "manager")
	return h
}

func (h *fulfilHarness) catalog() *ent.Client { return h.core.store.Catalog }

func (h *fulfilHarness) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

// ingest returns a series with S1 and S2 of two episodes each.
func (h *fulfilHarness) ingest() []int64 {
	h.t.Helper()
	h.tvdb++
	input := model.TVCatalogSeries{TVDBID: h.tvdb, Title: fmt.Sprintf("Series %d", h.tvdb)}
	for n := 1; n <= 2; n++ {
		id := h.tvdb*1000 + int64(n)*10
		input.Seasons = append(input.Seasons, model.TVCatalogSeason{TVDBID: id, Number: n, Episodes: []model.TVCatalogEpisode{{TVDBID: id + 1, Number: 1}, {TVDBID: id + 2, Number: 2}}})
	}
	series, _, err := tvcatalog.IngestTVSeries(h.t.Context(), h.core.store, input)
	h.must(err)
	return append([]int64{series.ID}, h.catalog().Entity.Query().Where(entity.ParentIDEQ(series.ID)).Order(entity.ByNumber()).IDsX(h.t.Context())...)
}

func (h *fulfilHarness) create(p access.Principal, target int64) (RequestResult, error) {
	h.keys++
	no, all := false, gen.RequestPresetAll
	body := gen.CreateUserRequest{SlotId: tv.MonitoringSlotID, Preset: &all, SearchOnFulfil: &no}
	h.must(body.Target.FromRequestEntityTarget(gen.RequestEntityTarget{EntityId: strconv.FormatInt(target, 10)}))
	return h.core.CreateUserRequest(httpapi.WithPrincipal(h.t.Context(), p), gen.CreateUserRequestParams{IdempotencyKey: fmt.Sprint("k", h.keys)}, body)
}

func (h *fulfilHarness) request(target int64) int64 {
	h.t.Helper()
	res, err := h.create(h.alice, target)
	if err != nil || res.Body.Status != gen.UserRequestStatusPending {
		h.t.Fatalf("create: %+v %v", res.Body, err)
	}
	id, err := strconv.ParseInt(res.Body.Id, 10, 64)
	h.must(err)
	return id
}

func (h *fulfilHarness) row(id int64) *ent.Intent {
	return h.catalog().Intent.GetX(h.t.Context(), id)
}

func (h *fulfilHarness) read(id int64) RequestResult {
	h.t.Helper()
	res, err := h.core.GetUserRequest(httpapi.WithPrincipal(h.t.Context(), h.mod), strconv.FormatInt(id, 10), gen.GetUserRequestParams{})
	h.must(err)
	return res
}

// reports checks why an approved request is not fulfilled.
func (h *fulfilHarness) reports(id int64, state gen.RequestFulfilmentState, reason gen.RequestFulfilmentReason) {
	h.t.Helper()
	body := h.read(id).Body
	if got := body.Fulfilment; body.Status != gen.UserRequestStatusApproved || got == nil || got.State != state || got.Reason == nil || *got.Reason != reason {
		h.t.Fatalf("request is %s with %+v, want %s because of %s", body.Status, got, state, reason)
	}
}

func (h *fulfilHarness) approveAs(p access.Principal, id int64, key string) (RequestResult, error) {
	return h.core.ApproveUserRequest(httpapi.WithPrincipal(h.t.Context(), p), strconv.FormatInt(id, 10),
		gen.ApproveUserRequestParams{IdempotencyKey: key, IfMatch: h.read(id).ETag}, nil)
}

// approve expects a deferred approval and returns its job.
func (h *fulfilHarness) approve(id int64) *rivertype.JobRow {
	h.t.Helper()
	res, err := h.approveAs(h.mod, id, fmt.Sprint("approve-", id))
	if err != nil || res.Body.Status != gen.UserRequestStatusApproved || res.Body.FulfilledAt != nil {
		h.t.Fatalf("deferred approval: %+v %v", res.Body, err)
	}
	if row := h.row(id); row.FulfilmentRootID == nil || *row.FulfilmentRootID != tv.MonitoringRootID || *row.DecidedBy != "mod" {
		h.t.Fatalf("deferred request: %+v", row)
	}
	jobs := h.jobs(id)
	if len(jobs) != 1 || jobs[0].State != rivertype.JobStateScheduled {
		h.t.Fatalf("jobs = %+v", jobs)
	}
	return jobs[0]
}

func (h *fulfilHarness) withdraw(id int64) error {
	_, err := h.core.WithdrawUserRequest(httpapi.WithPrincipal(h.t.Context(), h.alice), strconv.FormatInt(id, 10),
		gen.WithdrawUserRequestParams{IdempotencyKey: fmt.Sprint("withdraw-", id), IfMatch: h.read(id).ETag})
	return err
}

func (h *fulfilHarness) jobs(id int64) (out []*rivertype.JobRow) {
	h.t.Helper()
	list, err := h.core.store.Queue.JobList(h.t.Context(), river.NewJobListParams().Kinds(requestpolicy.FulfilArgs{}.Kind()).First(100))
	h.must(err)
	for _, job := range list.Jobs {
		if jobRequest(h.t, job) == id {
			out = append(out, job)
		}
	}
	return out
}

func (h *fulfilHarness) start() {
	h.must(h.core.store.Queue.Start(context.WithoutCancel(h.t.Context())))
}

func (h *fulfilHarness) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	h.must(h.core.store.Queue.StopAndCancel(ctx))
}

// run makes a waiting job available and returns it once it has run again.
func (h *fulfilHarness) run(job *rivertype.JobRow, want rivertype.JobState) *rivertype.JobRow {
	h.t.Helper()
	ctx := h.t.Context()
	before, err := h.core.store.Queue.JobGet(ctx, job.ID)
	h.must(err)
	_, err = h.core.store.Queue.JobRetry(ctx, job.ID)
	h.must(err)
	return h.await(job.ID, before.AttemptedAt, want)
}

func (h *fulfilHarness) await(id int64, last *time.Time, want rivertype.JobState) *rivertype.JobRow {
	h.t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		job, err := h.core.store.Queue.JobGet(h.t.Context(), id)
		h.must(err)
		if job.State == want && job.AttemptedAt != nil && (last == nil || job.AttemptedAt.After(*last)) {
			return job
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("job is %s, want %s: %+v", job.State, want, job.Errors)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// effects counts everything that fulfilment can write.
func (h *fulfilHarness) effects() [6]int {
	ctx, c := h.t.Context(), h.catalog()
	return [6]int{c.Title.Query().CountX(ctx), c.TitleSlot.Query().CountX(ctx), c.ItemSlot.Query().CountX(ctx), c.Follow.Query().CountX(ctx),
		c.Event.Query().Where(event.TypeEQ("item_slot.monitoring_changed")).CountX(ctx), c.Intent.Query().Where(intent.OriginEQ(intent.OriginUserRequest)).Where(intent.FulfilledAtNotNil()).CountX(ctx)}
}

func (h *fulfilHarness) unchanged(want [6]int) {
	h.t.Helper()
	if got := h.effects(); got != want {
		h.t.Fatalf("effects = %v, want %v", got, want)
	}
}

func (h *fulfilHarness) offline() { h.must(os.Rename(h.library, h.library+"-offline")) }
func (h *fulfilHarness) online()  { h.must(os.Rename(h.library+"-offline", h.library)) }

func TestDeferredRequestFulfilment(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		h := newFulfilHarness(t, config)
		c := h.catalog()
		h.start()
		stub := func(id int64, state entity.CatalogState) { c.Entity.UpdateOneID(id).SetCatalogState(state).ExecX(ctx) }
		sum := func(a, b [6]int) [6]int {
			for i := range a {
				a[i] += b[i]
			}
			return a
		}

		// A season becomes a stub again after the request was made.
		one := h.ingest()
		id := h.request(one[0])
		stub(one[2], "stub")
		start := h.effects()
		broken := h.mod
		broken.CredentialKind = "invalid"
		if _, err := h.approveAs(broken, id, "broken"); err == nil {
			t.Fatal("expected a failed audit")
		}
		if row := h.row(id); row.Status != "pending" || row.FulfilmentRootID != nil || len(h.jobs(id)) != 0 {
			t.Fatalf("a rolled back approval left %+v", row)
		}
		job := h.approve(id)
		entry := c.AuditEvent.Query().Where(auditevent.OperationIDEQ("approveUserRequest"), auditevent.OutcomeEQ("ok")).OnlyX(ctx)
		if entry.Diff["fulfilled"] != false {
			t.Fatalf("audit: %+v", entry.Diff)
		}
		// Waiting uses no attempt and has no effects.
		for range 3 {
			job = h.run(job, rivertype.JobStateScheduled)
		}
		if job.Attempt > 1 && job.MaxAttempts-job.Attempt < 24 || len(job.Errors) != 0 {
			t.Fatalf("waiting consumed attempts: %+v", job)
		}
		h.unchanged(start)
		h.reports(id, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonMetadataIncomplete)
		stub(one[2], "complete")

		// An unexpected error is not a refusal: River retries it.
		_, err := h.core.store.State.DB.ExecContext(ctx, "ALTER TABLE follows RENAME TO follows_away")
		h.must(err)
		_, err = h.core.store.Queue.JobRetry(ctx, job.ID)
		h.must(err)
		for deadline := time.Now().Add(30 * time.Second); *h.read(id).Body.Fulfilment.Reason != gen.RequestFulfilmentReasonTemporaryError; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the failed attempt was not reported")
			}
		}
		h.reports(id, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonTemporaryError)
		_, err = h.core.store.State.DB.ExecContext(ctx, "ALTER TABLE follows_away RENAME TO follows")
		h.must(err)
		tag := requestapi.RequestTag(h.row(id), nil)
		h.await(job.ID, job.AttemptedAt, rivertype.JobStateCompleted)
		h.unchanged(sum(start, [6]int{1, 1, 4, 3, 4, 1}))
		if got := h.read(id).Body.Fulfilment; got.State != gen.RequestFulfilmentFulfilled || got.Reason != nil || got.JobId != nil {
			t.Fatalf("fulfilled request reports %+v", got)
		}
		if row := h.row(id); row.Status != "approved" || row.FulfilledAt == nil || requestapi.RequestTag(row, nil) == tag {
			t.Fatalf("fulfilled request: %+v", row)
		}
		// A duplicate delivery finds the stamp and changes nothing.
		again, err := h.core.store.Queue.Insert(ctx, requestpolicy.FulfilArgs{Version: 1, RequestID: id}, nil)
		h.must(err)
		done := h.effects()
		h.await(again.Job.ID, nil, rivertype.JobStateCancelled)
		h.unchanged(done)

		// A job that was queued before reasons were recorded has none.
		three := h.ingest()
		old := h.deferred(three[1])
		h.reports(jobRequest(t, old), gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonStorageUnavailable)
		_, err = h.core.store.State.DB.ExecContext(ctx, store.Bind(h.core.store.IsPostgres(), "UPDATE river_job SET metadata = '{}' WHERE id = ?"), old.ID)
		h.must(err)
		h.reports(jobRequest(t, old), gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonQueued)
		h.run(old, rivertype.JobStateCompleted)
		done = h.effects()

		// A withdrawal before the root returns leaves nothing monitored.
		two := h.ingest()
		id = h.request(two[1])
		h.offline()
		job = h.approve(id)
		if dup, err := h.core.store.Queue.Insert(ctx, requestpolicy.FulfilArgs{Version: 1, RequestID: id}, nil); err != nil || !dup.UniqueSkippedAsDuplicate || dup.Job.ID != job.ID {
			t.Fatalf("a second job was accepted: %+v %v", dup, err)
		}
		job = h.run(job, rivertype.JobStateScheduled)
		h.must(h.withdraw(id))
		h.online()
		h.run(job, rivertype.JobStateCancelled)
		h.unchanged(done)
		if row := h.row(id); row.Status != "withdrawn" || row.FulfilledAt != nil {
			t.Fatalf("withdrawn request: %+v", row)
		}

		// A refusal that appears while the job waits undoes the earlier season
		// and is tried again after it is resolved.
		id = h.request(two[0])
		h.offline()
		job = h.approve(id)
		h.online()
		conflict := c.Follow.Create().SetEntityID(two[2]).SetSlotDefinitionID(tv.MonitoringSlotID).SetAdmission("all").SetMonitor("none").SetSearchOnAdd(false).SaveX(ctx)
		blocked := h.effects()
		job = h.run(job, rivertype.JobStateScheduled)
		h.unchanged(blocked)
		h.reports(id, gen.RequestFulfilmentBlocked, gen.RequestFulfilmentReasonMonitoringConflict)
		c.Follow.DeleteOne(conflict).ExecX(ctx)
		h.run(job, rivertype.JobStateCompleted)
		h.unchanged(sum(done, [6]int{1, 1, 4, 3, 4, 1}))

		// The series moves to a root that the approver was not authorized for.
		placement := c.TitleSlot.Query().Where(titleslot.HasTitleWith(title.EntityIDEQ(three[0]))).OnlyX(ctx)
		c.RootFolder.Create().SetID("elsewhere").SetPath(h.library + "-elsewhere").SetMediaKind("tv").SetSlotDefinitionID(tv.MonitoringSlotID).SetMarker(uuid.New()).SaveX(ctx)
		id = h.request(three[2])
		h.offline()
		job = h.approve(id)
		h.online()
		c.TitleSlot.UpdateOneID(placement.ID).SetRootFolderID("elsewhere").ExecX(ctx)
		moved := h.effects()
		job = h.run(job, rivertype.JobStateScheduled)
		h.unchanged(moved)
		h.reports(id, gen.RequestFulfilmentBlocked, gen.RequestFulfilmentReasonPlacementChanged)
		c.TitleSlot.UpdateOneID(placement.ID).SetRootFolderID(tv.MonitoringRootID).SetMonitored(false).ExecX(ctx)
		job = h.run(job, rivertype.JobStateScheduled)
		h.unchanged(moved)
		h.reports(id, gen.RequestFulfilmentBlocked, gen.RequestFulfilmentReasonPlacementPaused)
		c.TitleSlot.UpdateOneID(placement.ID).SetMonitored(true).ExecX(ctx)
		h.run(job, rivertype.JobStateCompleted)

		// Approval refuses what waiting cannot resolve, even beside a stub.
		four := h.ingest()
		id = h.request(four[0])
		stub(four[1], "stub")
		stub(four[2], "tombstoned")
		h.refused(id)
		stub(four[2], "complete")
		for _, p := range c.QualityProfile.Query().AllX(ctx) {
			if p.Name == tv.MonitoringProfileName {
				c.QualityProfile.UpdateOneID(p.ID).SetName("renamed").ExecX(ctx)
				h.refused(id)
				c.QualityProfile.UpdateOneID(p.ID).SetName(tv.MonitoringProfileName).ExecX(ctx)
			}
		}
		c.SlotDefinition.Create().SetID("tv-uhd").SetName("UHD").SetMediaKind("tv").SetQualityFamily("video").SetScoreDomain("tv").SetDiscriminator("UHD").SaveX(ctx)
		uhd := c.Intent.Create().SetOrigin(intent.OriginUserRequest).SetRequestedBy("alice").SetEntityID(four[0]).SetTargetKey(model.EntityTargetKey(four[0])).SetSlotDefinitionID("tv-uhd").SetIncludeSpecials(false).SetQuotaUnits(2).
			SetPreset(intent.PresetAll).SetSearchOnFulfil(false).SetStatus("pending").SaveX(ctx)
		h.refused(uhd.ID)

		if c.TVSearch.Query().CountX(ctx) != 0 || c.Download.Query().CountX(ctx) != 0 {
			t.Fatal("fulfilment started acquisition")
		}
		h.stop()
	})
}

func TestDeferredRequestContention(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		h := newFulfilHarness(t, config)
		h.start()
		parallel := func(work ...func() error) []error {
			errs := make([]error, len(work))
			var wg sync.WaitGroup
			for i, f := range work {
				wg.Go(func() { errs[i] = f() })
			}
			wg.Wait()
			return errs
		}

		// Concurrent approvals produce one decision and one job.
		id := h.request(h.ingest()[1])
		h.offline()
		tag, approvals := requestapi.RequestTag(h.row(id), nil), make([]func() error, 6)
		for i := range approvals {
			approvals[i] = func() error {
				_, err := h.core.ApproveUserRequest(httpapi.WithPrincipal(ctx, h.mod), strconv.FormatInt(id, 10),
					gen.ApproveUserRequestParams{IdempotencyKey: fmt.Sprint("race", i), IfMatch: tag}, nil)
				return err
			}
		}
		won := 0
		for _, err := range parallel(approvals...) {
			if err == nil {
				won++
			} else if requestProblemCode(t, err) != "precondition_failed" {
				t.Fatal(err)
			}
		}
		if jobs := h.jobs(id); won != 1 || len(jobs) != 1 {
			t.Fatalf("%d approvals, %d jobs", won, len(jobs))
		}
		h.online()

		// A withdrawal races the job. Either the job applied everything first,
		// or nothing was applied.
		for range 5 {
			target := h.ingest()[1]
			job := h.deferred(target)
			id := jobRequest(t, job)
			before := h.effects()
			var withdrawErr error
			parallel(func() error { withdrawErr = h.withdraw(id); return nil }, func() error {
				_, err := h.core.store.Queue.JobRetry(ctx, job.ID)
				return err
			})
			row := h.row(id)
			if row.Status == "withdrawn" && row.FulfilledAt == nil {
				h.await(job.ID, nil, rivertype.JobStateCancelled)
				h.unchanged(before)
				continue
			}
			h.await(job.ID, nil, rivertype.JobStateCompleted)
			if withdrawErr != nil && requestProblemCode(t, withdrawErr) != "precondition_failed" {
				t.Fatal(withdrawErr)
			}
			for i, added := range [6]int{1, 1, 2, 1, 2, 1} {
				before[i] += added
			}
			h.unchanged(before)
		}
		h.stop()
	})
}

func TestDeferredRequestRestart(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		h := newFulfilHarness(t, config)
		waiting, interrupted := h.deferred(h.ingest()[1]), h.deferred(h.ingest()[1])
		before := h.effects()

		// Leave one job as a process that died while running it does.
		bind := func(query string) string { return store.Bind(h.core.store.IsPostgres(), query) }
		var attempted any = time.Now().UTC().Add(-time.Hour)
		if !h.core.store.IsPostgres() {
			attempted = time.Now().UTC().Add(-time.Hour).Format("2006-01-02 15:04:05.000")
		}
		_, err := h.core.store.State.DB.ExecContext(ctx, bind("UPDATE river_job SET state = 'running', attempt = 1, attempted_at = ? WHERE id = ?"), attempted, interrupted.ID)
		h.must(err)
		dead, err := h.core.store.Queue.JobGet(ctx, interrupted.ID)
		h.must(err)
		id := jobRequest(t, interrupted)
		late := &river.Job[requestpolicy.FulfilArgs]{JobRow: dead, Args: requestpolicy.FulfilArgs{Version: 1, RequestID: id}}

		h.reopen()
		h.start()
		h.run(waiting, rivertype.JobStateCompleted)
		h.await(interrupted.ID, dead.AttemptedAt, rivertype.JobStateCompleted)
		for i, added := range [6]int{2, 2, 4, 2, 4, 2} {
			before[i] += added
		}
		h.unchanged(before)

		// The dead process's attempt cannot write, even if the stamp were absent.
		h.catalog().Intent.UpdateOneID(id).ClearFulfilledAt().ExecX(ctx)
		before[5]--
		if err := h.core.requests.FulfilWorker().Work(ctx, late); !errors.Is(err, store.ErrStaleClaim) {
			t.Fatalf("late attempt: %v", err)
		}
		h.unchanged(before)
		h.stop()
	})
}

// deferred approves a new request for target while the root is away.
func (h *fulfilHarness) deferred(target int64) *rivertype.JobRow {
	h.t.Helper()
	id := h.request(target)
	h.offline()
	defer h.online()
	return h.approve(id)
}

func (h *fulfilHarness) refused(id int64) {
	h.t.Helper()
	before := h.effects()
	if _, err := h.approveAs(h.mod, id, "refused"); requestProblemCode(h.t, err) != "conflict" {
		h.t.Fatalf("approval: %v", err)
	}
	h.unchanged(before)
	if row := h.row(id); row.Status != "pending" || row.FulfilmentRootID != nil || len(h.jobs(id)) != 0 {
		h.t.Fatalf("a refused approval left %+v", row)
	}
}

func jobRequest(t *testing.T, job *rivertype.JobRow) int64 {
	t.Helper()
	var args requestpolicy.FulfilArgs
	if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
		t.Fatal(err)
	}
	return args.RequestID
}
