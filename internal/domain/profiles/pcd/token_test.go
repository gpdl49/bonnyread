package pcd_test

import (
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
)

// PRF-007: anonymous access first; a refusal asks for a token, which is
// sent as basic auth x-access-token:<token>.
func TestPrivateRepositoryNeedsToken(t *testing.T) {
	repo := pcdtest.NewRepo(t)
	commit := repo.Commit("main", map[string]string{"pcd.json": `{"name":"private"}`, "ops/1.a.sql": "SELECT 1;"})
	srv := pcdtest.Serve(t, repo, "synthetic-token-not-a-secret", true)
	ctx := t.Context()

	if _, err := pcd.Head(ctx, pcd.Remote{URL: srv.URL}, "main"); !errors.Is(err, pcd.ErrAuthRequired) {
		t.Fatalf("anonymous head = %v, want ErrAuthRequired", err)
	}
	if _, err := pcd.Fetch(ctx, pcd.Remote{URL: srv.URL, Token: "wrong-token"}, pcd.Target{Branch: "main"}); !errors.Is(err, pcd.ErrAuthRequired) {
		t.Fatalf("wrong token fetch = %v, want ErrAuthRequired", err)
	}
	remote := pcd.Remote{URL: srv.URL, Token: srv.Token}
	head, err := pcd.Head(ctx, remote, "main")
	if err != nil || head != commit {
		t.Fatalf("head = %q, %v; want %s", head, err, commit)
	}
	snap, err := pcd.Fetch(ctx, remote, pcd.Target{Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Commit != commit || string(snap.Files["ops/1.a.sql"]) != "SELECT 1;" {
		t.Fatalf("snapshot = %s %v", snap.Commit, snap.Files)
	}
}

// A public repository never receives the token.
func TestPublicRepositoryIsFetchedAnonymously(t *testing.T) {
	repo := pcdtest.NewRepo(t)
	commit := repo.Commit("main", map[string]string{"pcd.json": `{"name":"public"}`})
	srv := pcdtest.Serve(t, repo, "synthetic-token-not-a-secret", false)
	srv.Token = "" // any credential would be refused below
	head, err := pcd.Head(t.Context(), pcd.Remote{URL: srv.URL, Token: "unused"}, "main")
	if err != nil || head != commit {
		t.Fatalf("head = %q, %v", head, err)
	}
}
