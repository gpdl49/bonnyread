package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/follow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

func submitSearchRequest(h *fulfilHarness, p access.Principal, key string, target int64, seasons ...gen.LocalID) (RequestResult, error) {
	h.t.Helper()
	search, all := true, gen.RequestPresetAll
	body := gen.CreateUserRequest{SlotId: tv.MonitoringSlotID, Preset: &all, SearchOnFulfil: &search}
	entityTarget := gen.RequestEntityTarget{EntityId: strconv.FormatInt(target, 10)}
	if len(seasons) != 0 {
		entityTarget.ChildEntityIds = &seasons
	}
	h.must(body.Target.FromRequestEntityTarget(entityTarget))
	return h.core.CreateUserRequest(httpapi.WithPrincipal(h.t.Context(), p), gen.CreateUserRequestParams{IdempotencyKey: key}, body)
}

func searchRequestID(h *fulfilHarness, res RequestResult, err error) int64 {
	h.t.Helper()
	h.must(err)
	id, err := strconv.ParseInt(res.Body.Id, 10, 64)
	h.must(err)
	return id
}

func requestTVSearchJobs(h *fulfilHarness, want int) []*rivertype.JobRow {
	h.t.Helper()
	ctx := h.t.Context()
	jobs, err := h.core.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(workflow.Args{}.Kind()).
		Where("args ->> 'action' = @action", river.NamedArgs{"action": workflow.TVSearchAction}))
	h.must(err)
	if rows := h.catalog().TVSearch.Query().CountX(ctx); rows != want || len(jobs.Jobs) != want {
		h.t.Fatalf("searches = %d, jobs = %d, want %d of each", rows, len(jobs.Jobs), want)
	}
	if h.catalog().Download.Query().ExistX(ctx) {
		h.t.Fatal("a request search created a download")
	}
	return jobs.Jobs
}

func TestRequestTVSearchImmediate(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		h := newFulfilHarness(t, config)
		c := h.catalog()
		series := h.ingest()
		tvdbID := strconv.FormatInt(h.tvdb, 10)
		// S1E1 and S2E1 have aired. S1E2 is in the future. Only S1 is requested.
		first := c.Item.Query().Where(item.ContainerIDEQ(series[1])).Order(item.ByID()).IDsX(ctx)
		second := c.Item.Query().Where(item.ContainerIDEQ(series[2])).Order(item.ByID()).IDsX(ctx)
		c.Item.Update().Where(item.IDIn(first[0], second[0])).SetReleaseAt(h.core.clock().Add(-time.Hour)).ExecX(ctx)
		c.Item.UpdateOneID(first[1]).SetReleaseAt(h.core.clock().Add(time.Hour)).ExecX(ctx)

		season := strconv.FormatInt(series[1], 10)
		res, err := submitSearchRequest(h, h.alice, "create-search", series[0], season)
		id := searchRequestID(h, res, err)
		if res.Body.Status != gen.UserRequestStatusPending || !valueOf(res.Body.SearchOnFulfil) {
			t.Fatalf("created request = %+v", res.Body)
		}
		replay, err := submitSearchRequest(h, h.alice, "create-search", series[0], season)
		h.must(err)
		if !replay.Replayed || replay.Body.Id != res.Body.Id {
			t.Fatalf("creation replay = %+v", replay)
		}
		if _, err := submitSearchRequest(h, h.alice, "overlap", series[1]); requestProblemCode(t, err) != "request_overlap" {
			t.Fatalf("overlap: %v", err)
		}
		requestTVSearchJobs(h, 0)

		before := h.effects()
		broken := h.mod
		broken.CredentialKind = "invalid"
		if _, err := h.approveAs(broken, id, "approve-search"); err == nil {
			t.Fatal("expected the audit to fail after fulfilment")
		}
		h.unchanged(before)
		requestTVSearchJobs(h, 0)
		approved, err := h.approveAs(h.mod, id, "approve-search")
		h.must(err)
		if approved.Body.FulfilledAt == nil {
			t.Fatal("approval was not fulfilled")
		}

		// Auto-approval for a second requester reuses the same active search
		// and has a separate receipt. The first request can then be withdrawn.
		member := h.mod
		member.Assignments, member.Grants = access.ScopedAssignments(&ent.User{ID: member.UserID}, []*ent.RoleAssignment{{Role: "member"}})
		auto, err := submitSearchRequest(h, member, "auto-search", series[1])
		h.must(err)
		if auto.Body.FulfilledAt == nil || valueOf(auto.Body.DecidedBy) != member.UserID {
			t.Fatalf("auto-approved request = %+v", auto.Body)
		}
		replay, err = submitSearchRequest(h, member, "auto-search", series[1])
		h.must(err)
		if !replay.Replayed || replay.Body.Id != auto.Body.Id {
			t.Fatalf("auto-approval replay = %+v", replay)
		}
		h.must(h.withdraw(id))
		replay, err = h.approveAs(h.mod, id, "approve-search")
		h.must(err)
		if !replay.Replayed || replay.Body.FulfilledAt == nil {
			t.Fatalf("approval replay = %+v", replay)
		}

		job := requestTVSearchJobs(h, 1)[0]
		search := c.TVSearch.Query().WithItemSlot().OnlyX(ctx)
		var args workflow.Args
		h.must(json.Unmarshal(job.EncodedArgs, &args))
		scope := workflow.TVRequestSearchScope{Root: tv.MonitoringRootID, SeriesID: series[0], SeasonID: series[1], Season: 1, Episode: 1}
		if args.Target != search.ID || valueOf(args.TVRequestScope) != scope ||
			search.Edges.ItemSlot.ItemID != first[0] || search.Edges.ItemSlot.SlotDefinitionID != tv.MonitoringSlotID ||
			c.Follow.Query().Where(follow.SearchOnAddEQ(true)).ExistX(ctx) {
			t.Fatalf("search = %+v, job = %+v", search, args)
		}

		// A search queued for another series becomes stale before the worker
		// starts. It must never query for that series.
		stale := h.ingest()
		staleEpisode := c.Item.Query().Where(item.ContainerIDEQ(stale[1])).Order(item.ByID()).IDsX(ctx)[0]
		c.Item.UpdateOneID(staleEpisode).SetReleaseAt(h.core.clock().Add(-time.Hour)).ExecX(ctx)
		res, err = submitSearchRequest(h, h.alice, "stale-search", stale[1])
		staleID := searchRequestID(h, res, err)
		_, err = h.approveAs(h.mod, staleID, "approve-stale")
		h.must(err)
		c.Entity.UpdateOneID(stale[1]).SetCatalogState(entity.CatalogStateStub).ExecX(ctx)
		var staleJob *rivertype.JobRow
		for _, candidate := range requestTVSearchJobs(h, 2) {
			if candidate.ID != job.ID {
				staleJob = candidate
			}
		}

		var exact atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			switch query.Get("t") {
			case "caps":
				fmt.Fprint(w, `<caps><searching><tv-search available="yes" supportedParams="tvdbid,season,ep"/></searching><categories><category id="5000" name="TV"/></categories></caps>`)
			case "tvsearch":
				if query.Get("tvdbid") != tvdbID || query.Get("season") != "1" || query.Get("ep") != "1" {
					t.Errorf("unexpected episode query: %s %s %s", query.Get("tvdbid"), query.Get("season"), query.Get("ep"))
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				exact.Add(1)
				fmt.Fprint(w, "<rss><channel></channel></rss>")
			default:
				t.Errorf("unexpected upstream operation %q", query.Get("t"))
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		defer upstream.Close()
		h.rotatePeers = true
		_, _, err = h.core.CreateIndexer(ctx, gen.IndexerCreate{Name: "Request TV", Driver: "newznab",
			BaseUrl: upstream.URL, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey)})
		h.must(err)
		h.start()
		defer h.stop()
		h.await(job.ID, nil, rivertype.JobStateCompleted)
		h.await(staleJob.ID, nil, rivertype.JobStateCancelled)
		if exact.Load() != 1 || c.TVSearch.GetX(ctx, search.ID).State != "succeeded" {
			t.Fatalf("search state = %s, exact queries = %d", c.TVSearch.GetX(ctx, search.ID).State, exact.Load())
		}
		requestTVSearchJobs(h, 2)
	})
}

func TestRequestTVSearchDeferred(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		h := newFulfilHarness(t, config)
		c := h.catalog()
		prepare := func(key string) (int64, []int64) {
			series := h.ingest()
			c.Item.Update().Where(item.ContainerIDIn(series[1:]...)).SetReleaseAt(h.core.clock().Add(-time.Hour)).ExecX(ctx)
			res, err := submitSearchRequest(h, h.alice, key, series[1])
			return searchRequestID(h, res, err), series
		}

		withdrawn, _ := prepare("withdrawn")
		pending, series := prepare("deferred")
		h.offline()
		withdrawnJob := h.approve(withdrawn)
		deferredJob := h.approve(pending)
		requestTVSearchJobs(h, 0)
		h.must(h.withdraw(withdrawn))
		h.online()
		// Once storage returns, the request still waits for catalog completion.
		c.Entity.UpdateOneID(series[1]).SetCatalogState(entity.CatalogStateStub).ExecX(ctx)

		// Fail after the River search insertion to exercise the deferred
		// fulfilment transaction's rollback and retry.
		var fail atomic.Bool
		publish := h.core.store.OnPublish
		h.core.store.OnPublish = func(ctx context.Context, tx *store.Tx, row *ent.Event) error {
			if row.Type == "job" && fail.Load() {
				return errors.New("synthetic job event failure")
			}
			return publish(ctx, tx, row)
		}
		h.start()
		defer h.stop()
		before := h.effects()
		h.run(withdrawnJob, rivertype.JobStateCancelled)
		deferredJob = h.run(deferredJob, rivertype.JobStateScheduled)
		h.reports(pending, gen.RequestFulfilmentWaiting, gen.RequestFulfilmentReasonMetadataIncomplete)
		h.unchanged(before)
		requestTVSearchJobs(h, 0)

		c.Entity.UpdateOneID(series[1]).SetCatalogState(entity.CatalogStateComplete).ExecX(ctx)
		fail.Store(true)
		deferredJob = h.run(deferredJob, rivertype.JobStateRetryable)
		h.unchanged(before)
		requestTVSearchJobs(h, 0)
		if h.row(pending).FulfilledAt != nil {
			t.Fatal("failed fulfilment left a stamp")
		}

		fail.Store(false)
		h.run(deferredJob, rivertype.JobStateCompleted)
		if h.row(pending).FulfilledAt == nil {
			t.Fatal("retry did not fulfil the request")
		}
		requestTVSearchJobs(h, 2)
		again, err := h.core.store.Queue.Insert(ctx, requestpolicy.FulfilArgs{Version: requestpolicy.FulfilVersion, RequestID: pending}, nil)
		h.must(err)
		h.await(again.Job.ID, nil, rivertype.JobStateCancelled)
		requestTVSearchJobs(h, 2)
	})
}
