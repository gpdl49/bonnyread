package app

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/fixture"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/search"
)

type conformanceDownloader struct{ adds atomic.Int32 }

func (*conformanceDownloader) Verify(context.Context, string) error { return nil }

func (daemon *conformanceDownloader) Add(_ context.Context, _ string, data []byte) (nzbfast.AddReceipt, error) {
	if len(data) == 0 {
		return nzbfast.AddReceipt{}, errors.New("fixture release is empty")
	}
	daemon.adds.Add(1)
	return nzbfast.AddReceipt{ClientID: "fixture-client"}, nil
}

func (daemon *conformanceDownloader) Observe(context.Context, string, string) (nzbfast.Observation, error) {
	if daemon.adds.Load() == 0 {
		return nzbfast.Observation{Phase: "submission_unknown", Detail: "marker_absent"}, nil
	}
	return nzbfast.Observation{Phase: "downloading", ClientID: "fixture-client"}, nil
}

func TestPlatformConcurrentGrab(t *testing.T) {
	checkPlatformEngines(t, checkConcurrentGrab)
}

func checkConcurrentGrab(t *testing.T, database store.DatabaseConfig) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	feed := httptest.NewUnstartedServer(nil)
	feed.Config.Handler = fixture.HTTP(&url.URL{Scheme: "http", Host: feed.Listener.Addr().String()}, "fixture-key")
	feed.Start()
	t.Cleanup(feed.Close)
	cfg := rootFolderTestConfig(t, false)
	cfg.Database = database
	cfg.IndexerOrigin, cfg.IndexerKey = feed.URL, "fixture-key"
	cfg.NodeID = "grab-a"
	daemon := &conformanceDownloader{}
	open := func(config Config) *App {
		t.Helper()
		node, err := Open(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = node.Close() })
		node.downloader = daemon
		if err := node.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := node.Stop(stop); err != nil {
				t.Error(err)
			}
		})
		return node
	}
	first := open(cfg)
	second := first
	if database.IsPostgres() {
		cfg.StateDir, cfg.NodeID = t.TempDir(), "grab-b"
		second = open(cfg)
	}

	owner, err := first.store.Catalog.User.Query().Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Authenticate with the installed Owner's persisted assignments.
	login, err := first.Login(ctx, owner.Username, "fixture testing password")
	if err != nil {
		t.Fatal(err)
	}
	principal, err := second.Authenticate(ctx, access.CredentialSession, login.Token)
	if err != nil || !principal.Authenticated() {
		t.Fatalf("cross-node authentication failed: %v", err)
	}
	ctx = httpapi.WithPrincipal(ctx, principal)
	execute := func(call httpapi.Call, want int) httpapi.Reply {
		t.Helper()
		reply, err := first.Execute(ctx, call)
		if err != nil || reply.Status != want {
			t.Fatalf("%s: status=%d, err=%v", call.Operation, reply.Status, err)
		}
		return reply
	}
	var item struct{ ID string }
	reply := execute(httpapi.Call{Operation: "monitorMovie", MetadataID: "fixture:lantern-harbor"}, http.StatusCreated)
	if err := json.Unmarshal(reply.Body, &item); err != nil {
		t.Fatal(err)
	}
	var query struct{ SearchID string }
	reply = execute(httpapi.Call{Operation: "createSearch", ItemID: item.ID}, http.StatusAccepted)
	if err := json.Unmarshal(reply.Body, &query); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, ctx, func() bool {
		row, err := second.store.Catalog.Search.Get(ctx, query.SearchID)
		return err == nil && row.State == search.StateSucceeded
	})
	type outcome struct {
		reply httpapi.Reply
		err   error
	}
	ready := make(chan struct{})
	outcomes := make(chan outcome, 2)
	nodes := []*App{first, second}
	for i, node := range nodes {
		go func() {
			<-ready
			key := []string{"grab-a", "grab-b"}[i]
			reply, err := node.Execute(ctx, httpapi.Call{
				Operation: "grabRelease", SearchID: query.SearchID, ResultID: fixture.AcceptedGUID,
				IdempotencyKey: key, RequestHash: key,
			})
			outcomes <- outcome{reply, err}
		}()
	}
	close(ready)
	accepted, refused := 0, 0
	for range nodes {
		result := <-outcomes
		var conflict *httpapi.Problem
		switch {
		case result.err == nil && result.reply.Status == http.StatusAccepted:
			accepted++
		case errors.As(result.err, &conflict) && conflict.Status == http.StatusConflict:
			refused++
		default:
			t.Fatalf("grab status = %d, err = %v", result.reply.Status, result.err)
		}
	}
	if accepted != 1 || refused != 1 {
		t.Fatalf("accepted %d grabs, refused %d", accepted, refused)
	}
	waitUntil(t, ctx, func() bool {
		jobs, err := first.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(workflow.Args{}.Kind()))
		if err != nil {
			t.Fatal(err)
		}
		submits := 0
		for _, job := range jobs.Jobs {
			var args workflow.Args
			if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
				t.Fatal(err)
			}
			if args.Action == "submit" {
				submits++
				if job.State != rivertype.JobStateCompleted {
					return false
				}
				if job.Attempt != 1 || len(job.AttemptedBy) != 1 {
					t.Fatalf("submit job %d ran %d times", job.ID, job.Attempt)
				}
			}
		}
		return submits == 1
	})
	if n, err := first.store.Catalog.Download.Query().Count(ctx); err != nil || n != 1 || daemon.adds.Load() != 1 {
		t.Fatalf("downloads=%d client adds=%d error=%v", n, daemon.adds.Load(), err)
	}
}
