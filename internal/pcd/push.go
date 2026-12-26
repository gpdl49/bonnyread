package pcd

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/storage/memory"
)

// Pushing a publish (07-profiles PRF-057, PRF-060, PRF-062, PRF-064; D28).
// The commit is built in memory on the depth-1 tip of the branch and pushed
// to refs/heads/<branch> directly; go-git v5.19.5 pushes from a depth-1
// clone (spike/pcdpush), so nothing is deepened and the git CLI is never
// used.
//
// A push error does not say what happened: a stale push from a shallow
// clone fails with plumbing.ErrObjectNotFound before sending anything, and a
// push whose success response is lost errors although the ref moved. So a
// failed push is classified by remote state, never by error type, exactly
// as D28 decides:
//
//	ls-remote fails                                  → unknown
//	tip == attempted                                 → reconciled (it landed)
//	tip == base, auth refusal                        → failed
//	tip == base, any other error                     → unknown
//	tip elsewhere, a walk from tip finds attempted   → reconciled
//	tip elsewhere, every path reaches base without   → stale (PRF-060 restart)
//	anything else (truncated, other root, fetch err) → unknown
//
// Only stale may be retried. Unknown is never replayed, because replaying a
// landed write would publish the same ops twice.

// PushOutcome is how a publisher treats a push attempt.
type PushOutcome string

const (
	PushPublished  PushOutcome = "published"
	PushReconciled PushOutcome = "reconciled"
	PushStale      PushOutcome = "stale"
	PushFailed     PushOutcome = "failed"
	PushUnknown    PushOutcome = "unknown"
)

// Landed reports whether the attempted commit is on the remote branch.
func (o PushOutcome) Landed() bool { return o == PushPublished || o == PushReconciled }

// walkDepth bounds the classification fetch, as in the spike.
const walkDepth = 32

// Author is a commit identity.
type Author struct{ Name, Email string }

// PushRequest is one commit to publish.
type PushRequest struct {
	Remote Remote
	Branch string
	// Base is the branch tip the commit builds on. Empty publishes the
	// first commit of an empty repository (PRF-063).
	Base string
	// Files are written over the base tree; other files are kept.
	Files   map[string][]byte
	Message string
	Author  Author
	When    time.Time
}

// PushResult is the outcome of a push.
type PushResult struct {
	Outcome PushOutcome
	// Commit is the attempted commit; Tip the remote branch tip after the
	// attempt, when it was read.
	Commit, Tip string
	Err         error
}

// ErrRemoteNotEmpty reports a repository that is not empty when the first
// publish of the Local database needs an empty one (PRF-063).
var ErrRemoteNotEmpty = errors.New("the repository is not empty")

// Push builds the commit and pushes it. A tip that already moved past Base
// is stale without pushing.
func Push(ctx context.Context, req PushRequest) PushResult {
	if err := CheckRemoteURL(req.Remote.URL); err != nil {
		return PushResult{Outcome: PushFailed, Err: err}
	}
	repo, err := git.Init(memory.NewStorage(), nil)
	if err != nil {
		return PushResult{Outcome: PushFailed, Err: err}
	}
	origin, err := repo.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{req.Remote.URL}})
	if err != nil {
		return PushResult{Outcome: PushFailed, Err: err}
	}
	tracking := plumbing.NewRemoteReferenceName("origin", req.Branch)
	var base *object.Commit
	if req.Base == "" {
		refs, err := ListRefs(ctx, req.Remote)
		if err != nil && !errors.Is(err, transport.ErrEmptyRemoteRepository) {
			return PushResult{Outcome: PushFailed, Err: err}
		}
		if len(refs) > 0 {
			return PushResult{Outcome: PushFailed, Err: ErrRemoteNotEmpty}
		}
	} else {
		err := withAuth(req.Remote, func(auth transport.AuthMethod) error {
			return origin.FetchContext(ctx, &git.FetchOptions{
				RefSpecs: []config.RefSpec{config.RefSpec("+refs/heads/" + req.Branch + ":" + tracking.String())},
				Depth:    1, Auth: auth, Tags: git.NoTags, CABundle: trustedCA(),
			})
		})
		if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
			return PushResult{Outcome: PushFailed, Err: fmt.Errorf("fetch %s: %w", req.Branch, fetchError(err))}
		}
		ref, err := repo.Reference(tracking, true)
		if err != nil {
			return PushResult{Outcome: PushFailed, Err: fmt.Errorf("%w: branch %q", ErrRefNotFound, req.Branch)}
		}
		if ref.Hash().String() != req.Base {
			return PushResult{Outcome: PushStale, Tip: ref.Hash().String(),
				Err: fmt.Errorf("the branch moved from %s to %s", short(req.Base), short(ref.Hash().String()))}
		}
		if base, err = repo.CommitObject(ref.Hash()); err != nil {
			return PushResult{Outcome: PushFailed, Err: err}
		}
	}
	commit, err := buildCommit(repo, base, req)
	if err != nil {
		return PushResult{Outcome: PushFailed, Err: err}
	}
	local := plumbing.NewBranchReferenceName(req.Branch)
	if err := repo.Storer.SetReference(plumbing.NewHashReference(local, commit)); err != nil {
		return PushResult{Outcome: PushFailed, Err: err}
	}
	spec := config.RefSpec(local.String() + ":" + local.String())
	pushErr := withAuth(req.Remote, func(auth transport.AuthMethod) error {
		return repo.PushContext(ctx, &git.PushOptions{RemoteName: "origin", RefSpecs: []config.RefSpec{spec}, Auth: auth, CABundle: trustedCA()})
	})
	return classifyPush(ctx, repo, req, plumbing.NewHash(req.Base), commit, pushErr)
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// buildCommit writes the base tree with req.Files over it and a commit on
// base.
func buildCommit(repo *git.Repository, base *object.Commit, req PushRequest) (plumbing.Hash, error) {
	files := map[string]plumbing.Hash{}
	modes := map[string]filemode.FileMode{}
	if base != nil {
		tree, err := base.Tree()
		if err != nil {
			return plumbing.ZeroHash, err
		}
		walker := object.NewTreeWalker(tree, true, nil)
		defer walker.Close()
		for {
			name, entry, err := walker.Next()
			if err != nil {
				break
			}
			if entry.Mode != filemode.Dir {
				files[name], modes[name] = entry.Hash, entry.Mode
			}
		}
	}
	for name, content := range req.Files {
		obj := repo.Storer.NewEncodedObject()
		obj.SetType(plumbing.BlobObject)
		w, err := obj.Writer()
		if err != nil {
			return plumbing.ZeroHash, err
		}
		if _, err := w.Write(content); err != nil {
			return plumbing.ZeroHash, err
		}
		if err := w.Close(); err != nil {
			return plumbing.ZeroHash, err
		}
		hash, err := repo.Storer.SetEncodedObject(obj)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		files[name], modes[name] = hash, filemode.Regular
	}
	root, err := writeTree(repo.Storer, "", files, modes)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	when := req.When
	if when.IsZero() {
		when = time.Now()
	}
	sig := object.Signature{Name: req.Author.Name, Email: req.Author.Email, When: when}
	commit := &object.Commit{Author: sig, Committer: sig, Message: req.Message, TreeHash: root}
	if base != nil {
		commit.ParentHashes = []plumbing.Hash{base.Hash}
	}
	obj := repo.Storer.NewEncodedObject()
	if err := commit.Encode(obj); err != nil {
		return plumbing.ZeroHash, err
	}
	return repo.Storer.SetEncodedObject(obj)
}

// writeTree writes the tree of directory dir ("" for the root) from the
// flat file list.
func writeTree(s storer.EncodedObjectStorer, dir string, files map[string]plumbing.Hash, modes map[string]filemode.FileMode) (plumbing.Hash, error) {
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	entries := map[string]object.TreeEntry{}
	subdirs := map[string]bool{}
	for name, hash := range files {
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}
		if first, _, nested := strings.Cut(rest, "/"); nested {
			subdirs[first] = true
			continue
		}
		entries[rest] = object.TreeEntry{Name: rest, Mode: modes[name], Hash: hash}
	}
	for sub := range subdirs {
		hash, err := writeTree(s, path.Join(dir, sub), files, modes)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		entries[sub] = object.TreeEntry{Name: sub, Mode: filemode.Dir, Hash: hash}
	}
	list := make([]object.TreeEntry, 0, len(entries))
	for _, e := range entries {
		list = append(list, e)
	}
	// git orders tree entries by name, with directories compared as if they
	// ended in "/".
	key := func(e object.TreeEntry) string {
		if e.Mode == filemode.Dir {
			return e.Name + "/"
		}
		return e.Name
	}
	slices.SortFunc(list, func(a, b object.TreeEntry) int { return strings.Compare(key(a), key(b)) })
	tree := &object.Tree{Entries: list}
	obj := s.NewEncodedObject()
	if err := tree.Encode(obj); err != nil {
		return plumbing.ZeroHash, err
	}
	return s.SetEncodedObject(obj)
}

func classifyPush(ctx context.Context, repo *git.Repository, req PushRequest, base, attempted plumbing.Hash, pushErr error) PushResult {
	result := PushResult{Commit: attempted.String()}
	if pushErr == nil {
		result.Outcome, result.Tip = PushPublished, attempted.String()
		return result
	}
	refs, err := ListRefs(ctx, req.Remote)
	if err != nil && !errors.Is(err, transport.ErrEmptyRemoteRepository) {
		result.Outcome, result.Err = PushUnknown, fmt.Errorf("push: %w; tip lookup: %v", pushErr, err)
		return result
	}
	tipText, present := refs["refs/heads/"+req.Branch]
	tip := plumbing.NewHash(tipText)
	result.Tip = tipText
	auth := errors.Is(pushErr, ErrAuthRequired) || authError(pushErr)
	switch {
	case present && tip == attempted:
		result.Outcome = PushReconciled
		return result
	case !present && base.IsZero(), present && tip == base:
		if auth {
			result.Outcome, result.Err = PushFailed, pushErr
		} else {
			result.Outcome, result.Err = PushUnknown, fmt.Errorf("push: %w; the remote is still at its previous state", pushErr)
		}
		return result
	case !present:
		// The branch disappeared: rewritten history, nothing provable.
		result.Outcome, result.Err = PushUnknown, fmt.Errorf("push: %w; the branch is gone", pushErr)
		return result
	}
	origin, _ := repo.Remote("origin")
	tracking := plumbing.NewRemoteReferenceName("origin", req.Branch)
	err = withAuth(req.Remote, func(a transport.AuthMethod) error {
		return origin.FetchContext(ctx, &git.FetchOptions{
			RefSpecs: []config.RefSpec{config.RefSpec("+refs/heads/" + req.Branch + ":" + tracking.String())},
			Depth:    walkDepth, Auth: a, Tags: git.NoTags, CABundle: trustedCA(),
		})
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		result.Outcome, result.Err = PushUnknown, fmt.Errorf("push: %w; fetch remote tip: %v", pushErr, err)
		return result
	}
	found, complete := walkTowardsBase(repo, tip, base, attempted)
	switch {
	case found:
		result.Outcome = PushReconciled
	case complete:
		result.Outcome, result.Err = PushStale, fmt.Errorf("push: %w; remote tip %s lacks %s", pushErr, short(tipText), short(attempted.String()))
	default:
		result.Outcome, result.Err = PushUnknown, fmt.Errorf("push: %w; history from %s to the base exceeds the walk depth or is unrelated", pushErr, short(tipText))
	}
	return result
}

// walkTowardsBase walks from tip without crossing base. found wins on any
// path. Otherwise complete is true only if every path ends at base (or, for
// a first publish with a zero base, at a root): a missing commit or a root
// other than base leaves ancestry unproven.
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
		if !base.IsZero() && h == base {
			continue
		}
		c, err := repo.CommitObject(h)
		if err != nil {
			complete = false
			continue
		}
		if len(c.ParentHashes) == 0 {
			if !base.IsZero() {
				complete = false
			}
			continue
		}
		stack = append(stack, c.ParentHashes...)
	}
	return false, complete
}
