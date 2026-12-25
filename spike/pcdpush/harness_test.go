package pcdpush

import (
	"bytes"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

// The remote side of every test is a disposable bare repository under
// t.TempDir(), served over HTTPS by the real `git http-backend` (CGI) on an
// httptest TLS server. The git CLI is used only to build and inspect those
// remotes; the publisher side under test uses go-git alone (PRF-007, PRF-064).

const (
	syntheticToken = "synthetic-token-not-a-secret"
	tokenUser      = "x-access-token"
	branch         = "main"
)

var baseTime = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// remote is a disposable bare repository behind an HTTPS smart-HTTP server.
type remote struct {
	t       *testing.T
	root    string // GIT_PROJECT_ROOT
	bare    string // root/db.git
	url     string
	caPEM   []byte
	seedDir string
	commits []string // seeded main history, oldest first

	// Fault injection for outcome-classification tests.
	dropPushResponse atomic.Bool // run receive-pack, then answer 502 (lost success)
	failPushNoWrite  atomic.Bool // answer receive-pack POST with 500 without running it
	failListing      atomic.Bool // answer upload-pack (ls-remote, fetch) with 503
	failFetchPost    atomic.Bool // answer the upload-pack POST (fetch, not ls-remote) with 503
}

func gitEnv(home string) []string {
	return append(os.Environ(),
		"HOME="+home,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+filepath.Join(home, "gitconfig"),
		"GIT_AUTHOR_NAME=Seed", "GIT_AUTHOR_EMAIL=seed@example.invalid",
		"GIT_COMMITTER_NAME=Seed", "GIT_COMMITTER_EMAIL=seed@example.invalid",
	)
}

// runGit runs the git CLI against a test remote or seed directory.
func (r *remote) git(dir string, args ...string) string {
	r.t.Helper()
	return runGitIn(r.t, r.root, dir, nil, args...)
}

func runGitIn(t *testing.T, home, dir string, extraEnv []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(gitEnv(home), extraEnv...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, errb.String())
	}
	return strings.TrimSpace(out.String())
}

// newRemote creates a bare repo seeded with nCommits synthetic PCD commits on
// main, a tag on an old commit and a second branch, so the advertisement holds
// refs whose objects a depth-1 clone of main does not have.
func newRemote(t *testing.T, nCommits int) *remote {
	t.Helper()
	root := t.TempDir()
	r := &remote{t: t, root: root, bare: filepath.Join(root, "db.git"), seedDir: filepath.Join(root, "seed")}
	if err := os.WriteFile(filepath.Join(root, "gitconfig"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.git(root, "init", "--bare", "--initial-branch="+branch, r.bare)
	r.git(r.bare, "config", "http.receivepack", "true")
	r.git(r.bare, "config", "receive.fsckObjects", "true")
	r.git(r.bare, "config", "receive.denyNonFastForwards", "true")
	r.git(r.bare, "config", "receive.denyDeletes", "true")

	r.git(root, "init", "--initial-branch="+branch, r.seedDir)
	writeFile(t, r.seedDir, "pcd.json", `{"name":"synthetic-db","version":"0.0.0"}`+"\n")
	for i := 1; i <= nCommits; i++ {
		writeFile(t, r.seedDir, fmt.Sprintf("ops/%d.seed.sql", i),
			fmt.Sprintf("INSERT INTO synthetic (id) VALUES (%d);\n", i))
		r.commitSeed(fmt.Sprintf("seed %d", i), i)
		r.commits = append(r.commits, r.git(r.seedDir, "rev-parse", "HEAD"))
		if i == 2 {
			r.git(r.seedDir, "tag", "-a", "v0.1.0", "-m", "synthetic tag")
		}
	}
	// A side branch off an old commit, with its own commit.
	r.git(r.seedDir, "checkout", "-q", "-b", "next", r.commits[0])
	writeFile(t, r.seedDir, "ops/side.sql", "-- side branch\n")
	r.commitSeed("side", 100)
	r.git(r.seedDir, "checkout", "-q", branch)
	r.git(r.seedDir, "push", "-q", r.bare, "main", "next", "--tags")

	r.serve()
	return r
}

func (r *remote) commitSeed(msg string, n int) {
	r.t.Helper()
	ts := baseTime.Add(time.Duration(n) * time.Hour).Format(time.RFC3339)
	r.git(r.seedDir, "add", "-A")
	runGitIn(r.t, r.root, r.seedDir, []string{"GIT_AUTHOR_DATE=" + ts, "GIT_COMMITTER_DATE=" + ts},
		"commit", "-q", "-m", msg)
}

// serve starts an HTTPS server: anonymous fetch, basic-auth push.
func (r *remote) serve() {
	backend, err := exec.LookPath("git")
	if err != nil {
		r.t.Fatal(err)
	}
	execPath := strings.TrimSpace(mustOutput(r.t, backend, "--exec-path"))
	h := &cgi.Handler{
		Path: filepath.Join(execPath, "git-http-backend"),
		Env: []string{
			"GIT_PROJECT_ROOT=" + r.root,
			"GIT_HTTP_EXPORT_ALL=1",
			"HOME=" + r.root,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=" + filepath.Join(r.root, "gitconfig"),
		},
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		isPush := strings.HasSuffix(req.URL.Path, "/git-receive-pack") ||
			req.URL.Query().Get("service") == "git-receive-pack"
		if isPush {
			u, p, ok := req.BasicAuth()
			if !ok || u != tokenUser || p != syntheticToken {
				w.Header().Set("WWW-Authenticate", `Basic realm="synthetic"`)
				http.Error(w, "auth required", http.StatusUnauthorized)
				return
			}
		}
		isUpload := strings.HasSuffix(req.URL.Path, "/git-upload-pack") ||
			req.URL.Query().Get("service") == "git-upload-pack"
		isPushPost := req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/git-receive-pack")
		switch {
		case isUpload && r.failListing.Load():
			http.Error(w, "synthetic outage", http.StatusServiceUnavailable)
			return
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/git-upload-pack") && r.failFetchPost.Load():
			http.Error(w, "synthetic fetch outage", http.StatusServiceUnavailable)
			return
		case isPushPost && r.failPushNoWrite.Load():
			http.Error(w, "synthetic failure before receive-pack", http.StatusInternalServerError)
			return
		case isPushPost && r.dropPushResponse.Load():
			h.ServeHTTP(httptest.NewRecorder(), req) // the ref update happens
			http.Error(w, "synthetic lost response", http.StatusBadGateway)
			return
		}
		h.ServeHTTP(w, req)
	}))
	r.t.Cleanup(srv.Close)
	r.url = srv.URL + "/db.git"
	r.caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}

func mustOutput(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// tip returns the remote's main hash.
func (r *remote) tip() string { return r.git(r.bare, "rev-parse", branch) }

// assertIntact checks the remote passes a strict fsck and still holds every
// seeded commit, the tag and the side branch.
func (r *remote) assertIntact(wantMainCount int) {
	r.t.Helper()
	r.git(r.bare, "fsck", "--full", "--strict", "--no-dangling")
	if got := r.git(r.bare, "rev-list", "--count", branch); got != fmt.Sprint(wantMainCount) {
		r.t.Fatalf("remote main has %s commits, want %d", got, wantMainCount)
	}
	for _, c := range r.commits {
		r.git(r.bare, "merge-base", "--is-ancestor", c, branch)
	}
	r.git(r.bare, "rev-parse", "--verify", "refs/tags/v0.1.0")
	r.git(r.bare, "rev-parse", "--verify", "refs/heads/next")
}

// --- publisher side: go-git only ---

func (r *remote) auth() *githttp.BasicAuth {
	return &githttp.BasicAuth{Username: tokenUser, Password: syntheticToken}
}

func (r *remote) shallowClone(t *testing.T) (*git.Repository, string) {
	t.Helper()
	dir := t.TempDir()
	repo, err := git.PlainClone(dir, false, &git.CloneOptions{
		URL:           r.url,
		ReferenceName: plumbing.NewBranchReferenceName(branch),
		SingleBranch:  true,
		Depth:         1,
		Tags:          git.NoTags,
		CABundle:      r.caPEM,
	})
	if err != nil {
		t.Fatalf("shallow clone: %v", err)
	}
	return repo, dir
}

var commitSeq int

// commitDraft writes one synthetic op file and commits it with go-git.
func commitDraft(t *testing.T, repo *git.Repository, dir, name string) plumbing.Hash {
	t.Helper()
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "ops/"+name+".sql", "INSERT INTO synthetic (note) VALUES ('"+name+"');\n")
	if _, err := wt.Add("ops/" + name + ".sql"); err != nil {
		t.Fatal(err)
	}
	commitSeq++
	sig := &object.Signature{Name: "Publisher", Email: "publisher@example.invalid",
		When: baseTime.Add(time.Duration(1000+commitSeq) * time.Hour)}
	h, err := wt.Commit("publish "+name, &git.CommitOptions{Author: sig, Committer: sig})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (r *remote) push(repo *git.Repository) error {
	return repo.Push(&git.PushOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{config.RefSpec("refs/heads/" + branch + ":refs/heads/" + branch)},
		Auth:       r.auth(),
		CABundle:   r.caPEM,
	})
}

func shallowHashes(t *testing.T, repo *git.Repository) []plumbing.Hash {
	t.Helper()
	s, err := repo.Storer.Shallow()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// localCommitCount walks HEAD's ancestry, stopping at shallow boundaries.
func localCommitCount(t *testing.T, repo *git.Repository) int {
	t.Helper()
	head, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	seen := map[plumbing.Hash]bool{}
	stack := []plumbing.Hash{head.Hash()}
	for len(stack) > 0 {
		h := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[h] {
			continue
		}
		seen[h] = true
		c, err := repo.CommitObject(h)
		if err != nil {
			continue // parent beyond the shallow boundary
		}
		n++
		stack = append(stack, c.ParentHashes...)
	}
	return n
}

// outcome is how a publisher should treat a push attempt. Only
// outcomeStale may trigger PRF-060's restart; outcomeUnknown must never be
// replayed blindly.
type outcome int

const (
	outcomePublished  outcome = iota // push returned success
	outcomeReconciled                // push errored, but the remote holds the attempted commit (lost success response)
	outcomeStale                     // remote moved and provably lacks the attempted commit: PRF-060 restart
	outcomeFailed                    // definite refusal before any write (auth); remote still at base
	outcomeUnknown                   // cannot tell; surface it, do not replay
)

func (o outcome) String() string {
	return [...]string{"published", "reconciled", "stale", "failed", "unknown"}[o]
}

// remoteTip asks the remote (ls-remote) for its current main hash.
func (r *remote) remoteTip(repo *git.Repository) (plumbing.Hash, error) {
	rem, err := repo.Remote("origin")
	if err != nil {
		return plumbing.ZeroHash, err
	}
	refs, err := rem.List(&git.ListOptions{CABundle: r.caPEM})
	if err != nil {
		return plumbing.ZeroHash, err
	}
	for _, ref := range refs {
		if ref.Name() == plumbing.NewBranchReferenceName(branch) {
			return ref.Hash(), nil
		}
	}
	return plumbing.ZeroHash, plumbing.ErrReferenceNotFound
}

// classifyPush decides what a push attempt did. base is the shallow commit the
// draft was built on; attempted is the commit that was pushed. go-git cannot
// be trusted to say: a stale shallow push errors as plumbing.ErrObjectNotFound,
// and a push whose success response is lost errors although the ref moved.
//
//  1. push returned nil: published.
//  2. ls-remote fails: unknown.
//  3. remote tip == attempted: reconciled (lost success response).
//  4. remote tip == base: failed if the error is a definite pre-write auth
//     refusal; otherwise unknown (the write may still land).
//  5. remote tip elsewhere: fetch it at walkDepth and walk back towards base.
//     attempted found: reconciled (it landed, others built on it).
//     every path ends at base: stale. Any path truncated by the shallow
//     boundary or ending at a root other than base, or the fetch fails:
//     unknown.
func (r *remote) classifyPush(repo *git.Repository, base, attempted plumbing.Hash, pushErr error, walkDepth int) (outcome, error) {
	if pushErr == nil {
		return outcomePublished, nil
	}
	tip, err := r.remoteTip(repo)
	if err != nil {
		return outcomeUnknown, fmt.Errorf("push: %w; tip lookup: %v", pushErr, err)
	}
	switch tip {
	case attempted:
		return outcomeReconciled, nil
	case base:
		if errors.Is(pushErr, transport.ErrAuthenticationRequired) ||
			errors.Is(pushErr, transport.ErrAuthorizationFailed) {
			return outcomeFailed, pushErr
		}
		return outcomeUnknown, fmt.Errorf("push: %w; remote still at base", pushErr)
	}
	err = repo.Fetch(&git.FetchOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{"+refs/heads/main:refs/remotes/origin/main"},
		Depth:      walkDepth,
		Tags:       git.NoTags,
		CABundle:   r.caPEM,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return outcomeUnknown, fmt.Errorf("push: %w; fetch remote tip: %v", pushErr, err)
	}
	found, complete := walkTowardsBase(repo, tip, base, attempted)
	switch {
	case found:
		return outcomeReconciled, nil
	case complete:
		return outcomeStale, fmt.Errorf("push: %w; remote tip %s lacks %s", pushErr, tip, attempted)
	default:
		return outcomeUnknown, fmt.Errorf("push: %w; history from %s to base exceeds walk depth %d", pushErr, tip, walkDepth)
	}
}

// walkTowardsBase walks from tip without crossing base (attempted, a child of
// base, cannot lie below it). found wins on any path. Otherwise complete is
// true only if every path ends at base: a path that hits a missing commit or a
// root commit other than base makes it false, since ancestry is unproven.
func walkTowardsBase(repo *git.Repository, tip, base, attempted plumbing.Hash) (found, complete bool) {
	complete = true
	seen := map[plumbing.Hash]bool{}
	stack := []plumbing.Hash{tip}
	for len(stack) > 0 {
		h := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[h] {
			continue
		}
		seen[h] = true
		if h == attempted {
			return true, true
		}
		if h == base {
			continue
		}
		c, err := repo.CommitObject(h)
		if err != nil {
			complete = false // truncated by the shallow boundary
			continue
		}
		if len(c.ParentHashes) == 0 {
			complete = false // a root other than base: unrelated or rewritten history
			continue
		}
		stack = append(stack, c.ParentHashes...)
	}
	return false, complete
}

// seedSync points the seed checkout at the remote's current main.
func (r *remote) seedSync() {
	r.t.Helper()
	r.git(r.seedDir, "fetch", "-q", r.bare, branch)
	r.git(r.seedDir, "checkout", "-q", "-B", branch, "FETCH_HEAD")
}

// orphanCommit makes a parentless commit with unrelated content in the seed
// checkout, on branch name, and returns its hash. The seed is left on name.
func (r *remote) orphanCommit(name string, n int) string {
	r.t.Helper()
	r.git(r.seedDir, "checkout", "-q", "--orphan", name)
	r.git(r.seedDir, "rm", "-rf", "-q", ".")
	writeFile(r.t, r.seedDir, "pcd.json", `{"name":"unrelated-db"}`+"\n")
	r.commitSeed("unrelated root "+name, n)
	return r.git(r.seedDir, "rev-parse", "HEAD")
}
