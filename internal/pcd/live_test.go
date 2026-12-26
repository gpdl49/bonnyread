package pcd

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestLiveDictionarry fetches Dictionarry over the network. It runs only
// with BONNYREAD_PCD_LIVE=1.
func TestLiveDictionarry(t *testing.T) {
	if os.Getenv("BONNYREAD_PCD_LIVE") != "1" {
		t.Skip("set BONNYREAD_PCD_LIVE=1 to fetch Dictionarry over the network")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	remote := Remote{URL: "https://github.com/Dictionarry-Hub/database"}
	head, err := Head(ctx, remote, "v2")
	if err != nil {
		t.Fatal(err)
	}
	snap, err := Fetch(ctx, remote, Target{Commit: "5be5a53a405c03e570f36b6c5b6a346b6a97ea57"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("head %s; pinned %s has %d files", head, snap.Commit, len(snap.Files))
	byBranch, err := Fetch(ctx, remote, Target{Branch: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	if byBranch.Commit != head {
		t.Fatalf("branch fetch %s, head %s", byBranch.Commit, head)
	}
	tag, err := Fetch(ctx, Remote{URL: "https://github.com/Dictionarry-Hub/schema"}, Target{Tag: "1.1.0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("schema 1.1.0 is %s with %d files", tag.Commit, len(tag.Files))
}
