package pcd_test

import (
	"errors"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
)

const pushToken = "synthetic-token-not-a-secret"

func pushRequest(srv *pcdtest.Server, base, op string) pcd.PushRequest {
	return pcd.PushRequest{
		Remote: pcd.Remote{URL: srv.URL, Token: srv.Token}, Branch: "main", Base: base,
		Files:   map[string][]byte{op: []byte("-- @operation: export\nSELECT 1;\n")},
		Message: "Publish " + op, Author: pcd.Author{Name: "Bonnyread", Email: "publish@example.test"},
		When: time.Unix(1700000100, 0),
	}
}

func servedDatabase(t *testing.T) (*pcdtest.Repo, *pcdtest.Server, string) {
	t.Helper()
	repo := pcdtest.NewRepo(t)
	base := repo.Commit("main", map[string]string{"pcd.json": `{"name":"synthetic"}`, "ops/1.first.sql": "SELECT 1;"})
	return repo, pcdtest.Serve(t, repo, pushToken, false), base
}

// D28: a clean push publishes; the next publish builds on it and keeps
// the earlier files.
func TestPushPublishesConsecutively(t *testing.T) {
	_, srv, base := servedDatabase(t)
	first := pcd.Push(t.Context(), pushRequest(srv, base, "ops/2.a.sql"))
	if first.Outcome != pcd.PushPublished || first.Tip != first.Commit || srv.Tip("main") != first.Commit {
		t.Fatalf("first = %+v, tip %s", first, srv.Tip("main"))
	}
	second := pcd.Push(t.Context(), pushRequest(srv, first.Commit, "ops/3.b.sql"))
	if second.Outcome != pcd.PushPublished || srv.Tip("main") != second.Commit {
		t.Fatalf("second = %+v", second)
	}
	if srv.Count("main") != "3" || srv.Show("main", "ops/1.first.sql") != "SELECT 1;" || srv.Show("main", "ops/2.a.sql") == "" {
		t.Fatal("history or tree lost a file")
	}
	srv.Fsck()
}

// A lost response after the remote applied the push reconciles to landed.
func TestPushLostResponseReconciles(t *testing.T) {
	_, srv, base := servedDatabase(t)
	srv.DropPushResponse.Store(true)
	res := pcd.Push(t.Context(), pushRequest(srv, base, "ops/2.a.sql"))
	if res.Outcome != pcd.PushReconciled || !res.Outcome.Landed() || srv.Tip("main") != res.Commit {
		t.Fatalf("result = %+v", res)
	}
}

// A tip that moved before the fetch is stale without pushing.
func TestPushStaleBeforePushing(t *testing.T) {
	repo, srv, base := servedDatabase(t)
	other := repo.Commit("main", map[string]string{"pcd.json": `{"name":"synthetic"}`, "ops/2.other.sql": "SELECT 2;"})
	srv.Sync(repo)
	res := pcd.Push(t.Context(), pushRequest(srv, base, "ops/2.a.sql"))
	if res.Outcome != pcd.PushStale || res.Tip != other || res.Commit != "" {
		t.Fatalf("result = %+v", res)
	}
}

// A racing publisher between fetch and push: the rejected push is stale
// once the walk from the new tip reaches the base without our commit.
func TestPushRaceClassifiedStale(t *testing.T) {
	repo, srv, base := servedDatabase(t)
	other := repo.Commit("main", map[string]string{"pcd.json": `{"name":"synthetic"}`, "ops/2.other.sql": "SELECT 2;"})
	srv.BeforePush = func() { srv.Sync(repo) }
	res := pcd.Push(t.Context(), pushRequest(srv, base, "ops/2.a.sql"))
	if res.Outcome != pcd.PushStale || res.Tip != other || res.Outcome.Landed() {
		t.Fatalf("result = %+v", res)
	}
}

// A server error that left the branch at the base is unknown, never failed:
// the client cannot prove the push did not land somewhere else.
func TestPushServerErrorIsUnknown(t *testing.T) {
	_, srv, base := servedDatabase(t)
	srv.FailPushNoWrite.Store(true)
	res := pcd.Push(t.Context(), pushRequest(srv, base, "ops/2.a.sql"))
	if res.Outcome != pcd.PushUnknown || srv.Tip("main") != base {
		t.Fatalf("result = %+v", res)
	}
}

// A refused credential with the branch unchanged is a definite failure.
func TestPushAuthRefusalFails(t *testing.T) {
	_, srv, base := servedDatabase(t)
	req := pushRequest(srv, base, "ops/2.a.sql")
	req.Remote.Token = "wrong-token"
	res := pcd.Push(t.Context(), req)
	if res.Outcome != pcd.PushFailed || res.Err == nil || srv.Tip("main") != base {
		t.Fatalf("result = %+v", res)
	}
}

// If the tip cannot be read after a failed push the outcome is unknown.
func TestPushTipLookupFailureIsUnknown(t *testing.T) {
	_, srv, base := servedDatabase(t)
	srv.BeforePush = func() { srv.FailListing.Store(true) }
	srv.DropPushResponse.Store(true)
	res := pcd.Push(t.Context(), pushRequest(srv, base, "ops/2.a.sql"))
	if res.Outcome != pcd.PushUnknown {
		t.Fatalf("result = %+v", res)
	}
}

// PRF-063: the first publish needs an empty repository.
func TestPushFirstCommitToEmptyRemote(t *testing.T) {
	srv := pcdtest.Serve(t, nil, pushToken, false)
	res := pcd.Push(t.Context(), pushRequest(srv, "", "ops/0.initial.sql"))
	if res.Outcome != pcd.PushPublished || srv.Tip("main") != res.Commit || srv.Count("main") != "1" {
		t.Fatalf("result = %+v", res)
	}
	again := pcd.Push(t.Context(), pushRequest(srv, "", "ops/0.initial.sql"))
	if again.Outcome != pcd.PushFailed || !errors.Is(again.Err, pcd.ErrRemoteNotEmpty) {
		t.Fatalf("second first-publish = %+v", again)
	}
	srv.Fsck()
}
