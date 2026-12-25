package pcdpush

import (
	"errors"
	"testing"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
)

const (
	seeded    = 6
	walkDepth = 32 // classifyPush fetch depth
)

// The clone really is depth 1: one commit, the tip recorded as shallow, its
// parent absent locally.
func TestShallowCloneIsDepthOne(t *testing.T) {
	r := newRemote(t, seeded)
	repo, _ := r.shallowClone(t)

	sh := shallowHashes(t, repo)
	if len(sh) != 1 || sh[0].String() != r.tip() {
		t.Fatalf("shallow = %v, want [%s]", sh, r.tip())
	}
	if n := localCommitCount(t, repo); n != 1 {
		t.Fatalf("local commits = %d, want 1", n)
	}
	if _, err := repo.CommitObject(plumbing.NewHash(r.commits[seeded-2])); err == nil {
		t.Fatal("parent of shallow tip is present locally")
	}
	t.Logf("RESULT clone depth=1 shallow=%s local_commits=1", sh[0])
}

// PRF-064: a commit whose parent is the shallow tip pushes, and the remote
// keeps its full history.
func TestPushFromShallowClone(t *testing.T) {
	r := newRemote(t, seeded)
	oldTip := r.tip()
	repo, dir := r.shallowClone(t)

	h := commitDraft(t, repo, dir, "draft-1")
	if err := r.push(repo); err != nil {
		t.Fatalf("push from shallow clone: %v", err)
	}
	if got := r.tip(); got != h.String() {
		t.Fatalf("remote tip = %s, want %s", got, h)
	}
	if p := r.git(r.bare, "rev-parse", branch+"^"); p != oldTip {
		t.Fatalf("pushed commit parent = %s, want %s", p, oldTip)
	}
	r.assertIntact(seeded + 1)
	t.Logf("RESULT push-from-depth-1 ok remote_main_commits=%d fsck=strict-clean", seeded+1)
}

// Two publishes in a row from the same clone: the second commit's parent is a
// local, non-shallow commit whose parent is shallow.
func TestConsecutivePushesFromShallowClone(t *testing.T) {
	r := newRemote(t, seeded)
	repo, dir := r.shallowClone(t)

	commitDraft(t, repo, dir, "draft-1")
	if err := r.push(repo); err != nil {
		t.Fatalf("first push: %v", err)
	}
	h2 := commitDraft(t, repo, dir, "draft-2")
	if err := r.push(repo); err != nil {
		t.Fatalf("second push: %v", err)
	}
	if r.tip() != h2.String() {
		t.Fatal("remote tip is not the second commit")
	}
	r.assertIntact(seeded + 2)
	t.Log("RESULT consecutive pushes ok")
}

// Two commits made locally before one push (pack holds two commits above the
// shallow boundary).
func TestPushTwoLocalCommitsAtOnce(t *testing.T) {
	r := newRemote(t, seeded)
	repo, dir := r.shallowClone(t)
	commitDraft(t, repo, dir, "draft-a")
	h := commitDraft(t, repo, dir, "draft-b")
	if err := r.push(repo); err != nil {
		t.Fatalf("push: %v", err)
	}
	if r.tip() != h.String() {
		t.Fatal("remote tip mismatch")
	}
	r.assertIntact(seeded + 2)
	t.Log("RESULT two-commit pack over shallow boundary ok")
}

// A depth-1 tip that is a merge commit (two missing parents).
func TestPushOnShallowMergeTip(t *testing.T) {
	r := newRemote(t, seeded)
	r.git(r.seedDir, "merge", "-q", "--no-ff", "-m", "merge next", "next")
	r.git(r.seedDir, "push", "-q", r.bare, branch)
	mergeTip := r.tip()
	repo, dir := r.shallowClone(t)
	if sh := shallowHashes(t, repo); len(sh) != 1 || sh[0].String() != mergeTip {
		t.Fatalf("shallow = %v, want merge tip %s", sh, mergeTip)
	}
	h := commitDraft(t, repo, dir, "after-merge")
	if err := r.push(repo); err != nil {
		t.Fatalf("push over merge tip: %v", err)
	}
	if r.tip() != h.String() {
		t.Fatal("remote tip mismatch")
	}
	r.git(r.bare, "fsck", "--full", "--strict", "--no-dangling")
	t.Log("RESULT push over shallow merge tip ok")
}

// PRF-007: anonymous push is refused with an auth error the caller can turn
// into a token request; nothing changes on the remote.
func TestAnonymousPushNeedsAuth(t *testing.T) {
	r := newRemote(t, seeded)
	oldTip := r.tip()
	repo, dir := r.shallowClone(t)
	commitDraft(t, repo, dir, "anon")
	err := repo.Push(&git.PushOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{"refs/heads/main:refs/heads/main"},
		CABundle:   r.caPEM,
	})
	if !errors.Is(err, transport.ErrAuthenticationRequired) {
		t.Fatalf("anonymous push err = %v, want ErrAuthenticationRequired", err)
	}
	if r.tip() != oldTip {
		t.Fatal("remote changed after refused push")
	}
	t.Logf("RESULT anonymous push -> %v", err)
}

// PRF-060: a stale shallow clone's push is refused before any pack is sent and
// the remote is untouched. go-git does not report it as non-fast-forward:
// its client-side fast-forward walk runs past the shallow boundary and fails
// with plumbing.ErrObjectNotFound. classifyPush identifies it as stale.
func TestNonFastForwardRejected(t *testing.T) {
	r := newRemote(t, seeded)
	repoA, dirA := r.shallowClone(t)
	repoB, dirB := r.shallowClone(t)
	base := plumbing.NewHash(r.tip())

	hB := commitDraft(t, repoB, dirB, "from-b")
	if err := r.push(repoB); err != nil {
		t.Fatalf("B push: %v", err)
	}
	hA := commitDraft(t, repoA, dirA, "from-a")
	err := r.push(repoA)
	if err == nil {
		t.Fatal("stale shallow push succeeded")
	}
	if !errors.Is(err, plumbing.ErrObjectNotFound) {
		t.Fatalf("stale shallow push err = %v (%T); go-git behaviour changed, re-run the spike", err, err)
	}
	if r.tip() != hB.String() {
		t.Fatal("remote tip moved after rejected push")
	}
	r.assertIntact(seeded + 1)
	if o, cerr := r.classifyPush(repoA, base, hA, err, walkDepth); o != outcomeStale {
		t.Fatalf("classified %v (%v), want stale", o, cerr)
	}
	t.Logf("RESULT stale push from shallow -> %q (remote unchanged); classified stale", err)
}

// For contrast: the same stale push from a full (non-shallow) clone gives
// go-git's plain-text "non-fast-forward update" error. It is not
// errors.Is-comparable with any exported sentinel either.
func TestNonFastForwardFromFullClone(t *testing.T) {
	r := newRemote(t, seeded)
	dir := t.TempDir()
	repoA, err := git.PlainClone(dir, false, &git.CloneOptions{URL: r.url, SingleBranch: true,
		ReferenceName: plumbing.NewBranchReferenceName(branch), CABundle: r.caPEM})
	if err != nil {
		t.Fatal(err)
	}
	repoB, dirB := r.shallowClone(t)
	commitDraft(t, repoB, dirB, "from-b")
	if err := r.push(repoB); err != nil {
		t.Fatal(err)
	}
	commitDraft(t, repoA, dir, "from-a")
	err = r.push(repoA)
	if err == nil || errors.Is(err, plumbing.ErrObjectNotFound) {
		t.Fatalf("full-clone stale push err = %v", err)
	}
	t.Logf("RESULT stale push from full clone -> %q (ErrNonFastForwardUpdate=%v ErrForceNeeded=%v)",
		err, errors.Is(err, git.ErrNonFastForwardUpdate), errors.Is(err, git.ErrForceNeeded))
}

// The race the pre-check cannot close: the remote moves between ls-remote and
// push. The push still fails safely and post-hoc classification catches it.
func TestStaleAfterPreCheck(t *testing.T) {
	r := newRemote(t, seeded)
	repoA, dirA := r.shallowClone(t)
	repoB, dirB := r.shallowClone(t)
	base := plumbing.NewHash(r.tip())
	hA := commitDraft(t, repoA, dirA, "from-a")

	if tip, err := r.remoteTip(repoA); err != nil || tip != base {
		t.Fatalf("pre-check tip = %s (%v), want %s", tip, err, base)
	}
	hB := commitDraft(t, repoB, dirB, "from-b")
	if err := r.push(repoB); err != nil {
		t.Fatal(err)
	}
	if o, err := r.classifyPush(repoA, base, hA, r.push(repoA), walkDepth); o != outcomeStale {
		t.Fatalf("classified %v (%v), want stale", o, err)
	}
	if r.tip() != hB.String() {
		t.Fatal("remote tip moved")
	}
	r.assertIntact(seeded + 1)
	t.Log("RESULT remote moved after pre-check -> push refused, classified stale")
}

// History preservation does not rest on the client check alone: a forced push
// from a stale shallow clone is refused by a remote that denies
// non-fast-forwards. bonnyread never forces; this pins the remote's guard.
func TestForcedStalePushRefusedByRemote(t *testing.T) {
	r := newRemote(t, seeded)
	repoA, dirA := r.shallowClone(t)
	repoB, dirB := r.shallowClone(t)
	hB := commitDraft(t, repoB, dirB, "from-b")
	if err := r.push(repoB); err != nil {
		t.Fatal(err)
	}
	commitDraft(t, repoA, dirA, "from-a")
	err := repoA.Push(&git.PushOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{"+refs/heads/main:refs/heads/main"},
		Auth:       r.auth(),
		CABundle:   r.caPEM,
	})
	if err == nil {
		t.Fatal("forced stale push accepted by a denyNonFastForwards remote")
	}
	if r.tip() != hB.String() {
		t.Fatal("remote tip moved")
	}
	r.assertIntact(seeded + 1)
	t.Logf("RESULT forced stale push -> %v (remote unchanged)", err)
}

// PRF-060 restart, in place: fetch depth 1 into the existing shallow clone,
// rebuild the draft commit on the new tip, push.
func TestRetryAfterNonFastForwardInPlace(t *testing.T) {
	r := newRemote(t, seeded)
	repoA, dirA := r.shallowClone(t)
	repoB, dirB := r.shallowClone(t)
	hB := commitDraft(t, repoB, dirB, "from-b")
	if err := r.push(repoB); err != nil {
		t.Fatal(err)
	}
	base := plumbing.NewHash(r.commits[seeded-1])
	stale := commitDraft(t, repoA, dirA, "from-a")
	if o, err := r.classifyPush(repoA, base, stale, r.push(repoA), walkDepth); o != outcomeStale {
		t.Fatalf("classified %v (%v), want stale", o, err)
	}

	err := repoA.Fetch(&git.FetchOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{"+refs/heads/main:refs/remotes/origin/main"},
		Depth:      1,
		Tags:       git.NoTags,
		CABundle:   r.caPEM,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) { // classifyPush already fetched
		t.Fatalf("depth-1 fetch into shallow clone: %v", err)
	}
	ref, err := repoA.Reference(plumbing.NewRemoteReferenceName("origin", branch), true)
	if err != nil || ref.Hash() != hB {
		t.Fatalf("origin/main = %v (%v), want %s", ref, err, hB)
	}
	wt, _ := repoA.Worktree()
	if err := wt.Reset(&git.ResetOptions{Commit: hB, Mode: git.HardReset}); err != nil {
		t.Fatalf("reset to fetched tip: %v", err)
	}
	hA := commitDraft(t, repoA, dirA, "from-a")
	if err := r.push(repoA); err != nil {
		t.Fatalf("retry push: %v", err)
	}
	if r.tip() != hA.String() {
		t.Fatal("remote tip is not the retried commit")
	}
	if p := r.git(r.bare, "rev-parse", branch+"^"); p != hB.String() {
		t.Fatalf("retried commit parent = %s, want B's %s", p, hB)
	}
	r.assertIntact(seeded + 2)
	t.Logf("RESULT retry in place ok shallow_after=%v", shallowHashes(t, repoA))
}

// PRF-060 restart with a fresh depth-1 clone instead of fetching in place.
func TestRetryAfterNonFastForwardFreshClone(t *testing.T) {
	r := newRemote(t, seeded)
	repoA, dirA := r.shallowClone(t)
	repoB, dirB := r.shallowClone(t)
	hB := commitDraft(t, repoB, dirB, "from-b")
	if err := r.push(repoB); err != nil {
		t.Fatal(err)
	}
	base := plumbing.NewHash(r.commits[seeded-1])
	stale := commitDraft(t, repoA, dirA, "from-a")
	if o, err := r.classifyPush(repoA, base, stale, r.push(repoA), walkDepth); o != outcomeStale {
		t.Fatalf("classified %v (%v), want stale", o, err)
	}
	repoA2, dirA2 := r.shallowClone(t)
	hA := commitDraft(t, repoA2, dirA2, "from-a")
	if err := r.push(repoA2); err != nil {
		t.Fatalf("retry push: %v", err)
	}
	if p := r.git(r.bare, "rev-parse", branch+"^"); p != hB.String() {
		t.Fatalf("parent = %s, want %s", p, hB)
	}
	if r.tip() != hA.String() {
		t.Fatal("tip mismatch")
	}
	r.assertIntact(seeded + 2)
	t.Log("RESULT retry via fresh clone ok")
}

// OPN-058 fallback: deepening the existing shallow clone for publish only
// works with go-git, and a push after deepening succeeds.
func TestDeepenFallback(t *testing.T) {
	r := newRemote(t, seeded)
	repo, dir := r.shallowClone(t)
	err := repo.Fetch(&git.FetchOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{"+refs/heads/main:refs/remotes/origin/main"},
		Depth:      3,
		Tags:       git.NoTags,
		CABundle:   r.caPEM,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		t.Fatalf("deepen fetch: %v", err)
	}
	n := localCommitCount(t, repo)
	sh := shallowHashes(t, repo)
	t.Logf("deepen depth=3: local_commits=%d shallow=%v fetch_err=%v", n, sh, err)
	if n != 3 {
		t.Fatalf("after deepening to 3, local commits = %d", n)
	}
	h := commitDraft(t, repo, dir, "after-deepen")
	if err := r.push(repo); err != nil {
		t.Fatalf("push after deepen: %v", err)
	}
	if r.tip() != h.String() {
		t.Fatal("tip mismatch")
	}
	r.assertIntact(seeded + 1)
	t.Logf("RESULT deepen fallback ok local_commits=%d", n)
}
