package pcdpush

import (
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
)

// These tests pin classifyPush on synthetic faults injected by the test
// server. A publisher acts only on its outcome: reconciled counts as
// published, stale restarts once (PRF-060), and failed or unknown surface an
// error with no replay.

// The receive-pack runs and the ref moves, but the client sees an error. The
// remote tip equals the attempted commit, so the attempt is reconciled as
// published and must not be replayed (a replay would publish the ops twice).
func TestLostSuccessResponseReconciled(t *testing.T) {
	r := newRemote(t, seeded)
	base := plumbing.NewHash(r.tip())
	repo, dir := r.shallowClone(t)
	h := commitDraft(t, repo, dir, "lost-ack")

	r.dropPushResponse.Store(true)
	err := r.push(repo)
	r.dropPushResponse.Store(false)
	if err == nil {
		t.Fatal("push with dropped response reported success")
	}
	if r.tip() != h.String() {
		t.Fatalf("remote tip = %s, want the attempted %s", r.tip(), h)
	}
	o, cerr := r.classifyPush(repo, base, h, err, walkDepth)
	if o != outcomeReconciled {
		t.Fatalf("classified %v (%v), want reconciled", o, cerr)
	}
	r.assertIntact(seeded + 1)
	t.Logf("RESULT lost success response: push err %q, remote == attempted -> reconciled", err)
}

// The success response is lost and another publisher then builds on the
// landed commit. The tip is neither base nor attempted, but the walk finds
// attempted, so this is reconciled, not stale.
func TestLostSuccessThenBuriedReconciled(t *testing.T) {
	r := newRemote(t, seeded)
	base := plumbing.NewHash(r.tip())
	repoA, dirA := r.shallowClone(t)
	hA := commitDraft(t, repoA, dirA, "lost-ack")
	r.dropPushResponse.Store(true)
	err := r.push(repoA)
	r.dropPushResponse.Store(false)
	if err == nil {
		t.Fatal("push with dropped response reported success")
	}

	repoB, dirB := r.shallowClone(t)
	hB := commitDraft(t, repoB, dirB, "on-top")
	if err := r.push(repoB); err != nil {
		t.Fatal(err)
	}
	o, cerr := r.classifyPush(repoA, base, hA, err, walkDepth)
	if o != outcomeReconciled {
		t.Fatalf("classified %v (%v), want reconciled", o, cerr)
	}
	if p := r.git(r.bare, "rev-parse", hB.String()+"^"); p != hA.String() {
		t.Fatalf("B's parent = %s, want A's %s", p, hA)
	}
	t.Log("RESULT lost success then buried under another publish -> reconciled")
}

// The ref moved but ls-remote fails. The outcome is unknown: replaying here
// would duplicate the landed commit.
func TestTipLookupFailureUnknown(t *testing.T) {
	r := newRemote(t, seeded)
	base := plumbing.NewHash(r.tip())
	repo, dir := r.shallowClone(t)
	h := commitDraft(t, repo, dir, "lost-ack")

	r.dropPushResponse.Store(true)
	r.failListing.Store(true)
	err := r.push(repo)
	o, cerr := r.classifyPush(repo, base, h, err, walkDepth)
	r.dropPushResponse.Store(false)
	r.failListing.Store(false)
	if o != outcomeUnknown {
		t.Fatalf("classified %v (%v), want unknown", o, cerr)
	}
	if r.tip() != h.String() {
		t.Fatal("expected the write to have landed (that is what makes replay unsafe)")
	}
	t.Logf("RESULT tip lookup failure -> unknown (%v); the write had landed", cerr)
}

// The server fails the push without writing and the tip is still base. The
// error is not a definite pre-write refusal, so the outcome is unknown, not
// failed or stale.
func TestAmbiguousFailureAtBaseUnknown(t *testing.T) {
	r := newRemote(t, seeded)
	base := plumbing.NewHash(r.tip())
	repo, dir := r.shallowClone(t)
	h := commitDraft(t, repo, dir, "server-500")

	r.failPushNoWrite.Store(true)
	err := r.push(repo)
	r.failPushNoWrite.Store(false)
	if err == nil {
		t.Fatal("push reported success")
	}
	o, cerr := r.classifyPush(repo, base, h, err, walkDepth)
	if o != outcomeUnknown {
		t.Fatalf("classified %v (%v), want unknown", o, cerr)
	}
	if r.tip() != base.String() {
		t.Fatal("remote moved")
	}
	t.Logf("RESULT non-auth error with remote at base -> unknown (%v)", cerr)
}

// An auth refusal happens before any write, so it is a definite failure.
func TestAuthRefusalFailed(t *testing.T) {
	r := newRemote(t, seeded)
	base := plumbing.NewHash(r.tip())
	repo, dir := r.shallowClone(t)
	h := commitDraft(t, repo, dir, "anon")
	err := repo.Push(&git.PushOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{"refs/heads/main:refs/heads/main"},
		CABundle:   r.caPEM,
	})
	o, cerr := r.classifyPush(repo, base, h, err, walkDepth)
	if o != outcomeFailed {
		t.Fatalf("classified %v (%v), want failed", o, cerr)
	}
	t.Log("RESULT auth refusal at base -> failed")
}

// Divergence deeper than the walk depth cannot be proven stale, so it is
// unknown. A deeper walk then proves it stale.
func TestDivergenceBeyondWalkDepth(t *testing.T) {
	r := newRemote(t, seeded)
	base := plumbing.NewHash(r.tip())
	repoA, dirA := r.shallowClone(t)
	repoB, dirB := r.shallowClone(t)
	for _, n := range []string{"b1", "b2", "b3"} {
		commitDraft(t, repoB, dirB, n)
	}
	if err := r.push(repoB); err != nil {
		t.Fatal(err)
	}
	hA := commitDraft(t, repoA, dirA, "from-a")
	err := r.push(repoA)

	if o, cerr := r.classifyPush(repoA, base, hA, err, 2); o != outcomeUnknown {
		t.Fatalf("walk depth 2: classified %v (%v), want unknown", o, cerr)
	}
	if o, cerr := r.classifyPush(repoA, base, hA, err, walkDepth); o != outcomeStale {
		t.Fatalf("walk depth %d: classified %v (%v), want stale", walkDepth, o, cerr)
	}
	r.assertIntact(seeded + 3)
	t.Log("RESULT divergence of 3 commits: depth 2 -> unknown, depth 32 -> stale")
}

// The remote's main is rewritten to unrelated history (one parentless root).
// The walk never reaches base, so staleness is unproven: unknown, not stale.
func TestDisconnectedRootUnknown(t *testing.T) {
	r := newRemote(t, seeded)
	base := plumbing.NewHash(r.tip())
	repoA, dirA := r.shallowClone(t)

	root := r.orphanCommit("rewrite", 200)
	r.git(r.seedDir, "push", "-q", r.bare, "rewrite:refs/heads/rewrite")
	r.git(r.bare, "update-ref", "refs/heads/main", root) // simulated forge-side rewrite

	hA := commitDraft(t, repoA, dirA, "from-a")
	err := r.push(repoA)
	if err == nil {
		t.Fatal("push onto rewritten remote succeeded")
	}
	if o, cerr := r.classifyPush(repoA, base, hA, err, walkDepth); o != outcomeUnknown {
		t.Fatalf("classified %v (%v), want unknown", o, cerr)
	}
	if r.tip() != root {
		t.Fatal("remote moved")
	}
	t.Log("RESULT remote rewritten to a disconnected root -> unknown")
}

// Mixed ancestry: the tip merges a line that reaches base with an unrelated
// root. Without attempted on any path the result is unknown; with attempted on
// the based line it is reconciled despite the unrelated root.
func TestMixedAncestry(t *testing.T) {
	t.Run("attempted absent", func(t *testing.T) {
		r := newRemote(t, seeded)
		base := plumbing.NewHash(r.tip())
		repoA, dirA := r.shallowClone(t)
		repoB, dirB := r.shallowClone(t)
		commitDraft(t, repoB, dirB, "from-b")
		if err := r.push(repoB); err != nil {
			t.Fatal(err)
		}
		r.mergeUnrelatedIntoMain(300)

		hA := commitDraft(t, repoA, dirA, "from-a")
		err := r.push(repoA)
		if err == nil {
			t.Fatal("stale push succeeded")
		}
		if o, cerr := r.classifyPush(repoA, base, hA, err, walkDepth); o != outcomeUnknown {
			t.Fatalf("classified %v (%v), want unknown", o, cerr)
		}
		t.Log("RESULT merge of based line and unrelated root, attempted absent -> unknown")
	})
	t.Run("attempted present", func(t *testing.T) {
		r := newRemote(t, seeded)
		base := plumbing.NewHash(r.tip())
		repoA, dirA := r.shallowClone(t)
		hA := commitDraft(t, repoA, dirA, "lost-ack")
		r.dropPushResponse.Store(true)
		err := r.push(repoA)
		r.dropPushResponse.Store(false)
		if err == nil {
			t.Fatal("push with dropped response reported success")
		}
		r.mergeUnrelatedIntoMain(301)

		if o, cerr := r.classifyPush(repoA, base, hA, err, walkDepth); o != outcomeReconciled {
			t.Fatalf("classified %v (%v), want reconciled", o, cerr)
		}
		t.Log("RESULT merge of landed attempted and unrelated root -> reconciled")
	})
}

// mergeUnrelatedIntoMain merges a parentless unrelated root into the remote's
// main (a fast-forward for the remote) and pushes it.
func (r *remote) mergeUnrelatedIntoMain(n int) {
	r.t.Helper()
	r.orphanCommit("unrelated", n)
	r.seedSync()
	r.git(r.seedDir, "merge", "-q", "--allow-unrelated-histories", "-X", "ours", "-m", "merge unrelated", "unrelated")
	r.git(r.seedDir, "push", "-q", r.bare, branch)
}

// ls-remote succeeds and shows divergence, but the fetch needed to walk fails:
// unknown, not stale.
func TestFetchErrorAfterListUnknown(t *testing.T) {
	r := newRemote(t, seeded)
	base := plumbing.NewHash(r.tip())
	repoA, dirA := r.shallowClone(t)
	repoB, dirB := r.shallowClone(t)
	commitDraft(t, repoB, dirB, "from-b")
	if err := r.push(repoB); err != nil {
		t.Fatal(err)
	}
	hA := commitDraft(t, repoA, dirA, "from-a")
	err := r.push(repoA)

	r.failFetchPost.Store(true)
	if tip, lerr := r.remoteTip(repoA); lerr != nil || tip == base {
		t.Fatalf("ls-remote under fetch outage = %s (%v); want it to succeed and show divergence", tip, lerr)
	}
	o, cerr := r.classifyPush(repoA, base, hA, err, walkDepth)
	r.failFetchPost.Store(false)
	if o != outcomeUnknown {
		t.Fatalf("classified %v (%v), want unknown", o, cerr)
	}
	t.Logf("RESULT ls-remote ok, fetch fails -> unknown (%v)", cerr)
}
