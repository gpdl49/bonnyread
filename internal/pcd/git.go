// Package pcd links Profilarr Compliant Databases and pulls them into the
// profile store (07-profiles §3.2 to §3.5, §5.1). It fetches the tree at one
// commit with go-git (PRF-007, PRF-008), checks the manifest (PRF-004 to
// PRF-006), replays the ops in a scratch SQLite (PRF-020, PRF-028), decodes
// the scratch tables into canonical upstream docs (PRF-021) and hands them
// to the store, which applies the pull in one transaction (PRF-026).
//
// Git state is never kept on disk: every fetch uses in-memory object storage
// and is discarded when the job ends, so any node can run any git job from
// the deployment database and the remote alone (PRF-105).
package pcd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"strings"
	"sync"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/memory"
)

var (
	// ErrAuthRequired reports a remote that refused anonymous access and no
	// token was configured, or refused the token (PRF-007).
	ErrAuthRequired = errors.New("the repository needs an access token")
	// ErrRefNotFound reports a branch, tag or commit the remote does not have.
	ErrRefNotFound = errors.New("the repository has no such branch, tag or commit")
	// ErrInvalidRemote reports a repository URL bonnyread does not fetch.
	ErrInvalidRemote = errors.New("invalid repository URL")
	// ErrTreeTooLarge reports a PCD tree beyond the fetch bounds.
	ErrTreeTooLarge = errors.New("the database tree is too large")
)

// Fetch bounds. Dictionarry v2 is about 4 MiB of ops.
const (
	maxFileBytes = 16 << 20
	maxTreeBytes = 128 << 20
	maxTreeFiles = 20000
)

// allowFileRemotes admits file:// remotes. Tests set it; production fetches
// over HTTPS only (PRF-007).
var allowFileRemotes = false

// caBundle is extra trust for test TLS servers (pcdtest.Serve). It is nil in
// production, where certificate verification uses the system roots
// (IAM-004).
var (
	caMu     sync.RWMutex
	caBundle []byte
)

// TrustCAForTests trusts a PEM bundle for every remote; nil removes it.
func TrustCAForTests(pem []byte) {
	caMu.Lock()
	defer caMu.Unlock()
	caBundle = pem
}

func trustedCA() []byte {
	caMu.RLock()
	defer caMu.RUnlock()
	return caBundle
}

// Remote is a repository and the optional token for it.
type Remote struct {
	URL string
	// Token is sent as basic auth x-access-token:<token> when anonymous
	// access is refused (PRF-007).
	Token string
}

// Target names what to fetch: exactly one of Branch, Tag or Commit.
type Target struct {
	Branch string
	Tag    string
	Commit string
}

func (r Target) String() string {
	switch {
	case r.Commit != "":
		return r.Commit
	case r.Tag != "":
		return "tag " + r.Tag
	default:
		return "branch " + r.Branch
	}
}

// Snapshot is the PCD part of the tree at one commit: pcd.json, ops/*.sql,
// tweaks/*.sql and README* at the root (PRF-018).
type Snapshot struct {
	Commit string
	Files  map[string][]byte
}

// CheckRemoteURL accepts an https URL with a host and no credentials.
func CheckRemoteURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidRemote, err)
	}
	switch {
	case u.Scheme == "file" && allowFileRemotes:
		return nil
	case u.Scheme != "https":
		return fmt.Errorf("%w: only https repositories are supported", ErrInvalidRemote)
	case u.Host == "":
		return fmt.Errorf("%w: the URL has no host", ErrInvalidRemote)
	case u.User != nil:
		return fmt.Errorf("%w: credentials belong in the token, not the URL", ErrInvalidRemote)
	case u.RawQuery != "" || u.Fragment != "":
		return fmt.Errorf("%w: the URL has a query or fragment", ErrInvalidRemote)
	}
	return nil
}

// withAuth runs op anonymously, then with the token when the remote asks for
// authentication (PRF-007).
func withAuth(remote Remote, op func(transport.AuthMethod) error) error {
	err := op(nil)
	if !authError(err) {
		return err
	}
	if remote.Token == "" {
		return ErrAuthRequired
	}
	err = op(&githttp.BasicAuth{Username: "x-access-token", Password: remote.Token})
	if authError(err) {
		return ErrAuthRequired
	}
	return err
}

func authError(err error) bool {
	return errors.Is(err, transport.ErrAuthenticationRequired) || errors.Is(err, transport.ErrAuthorizationFailed)
}

// ListRefs returns the remote's advertised refs by full name, for example
// refs/heads/v2 and refs/tags/1.1.0, mapped to their commit hashes.
func ListRefs(ctx context.Context, remote Remote) (map[string]string, error) {
	if err := CheckRemoteURL(remote.URL); err != nil {
		return nil, err
	}
	r := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{Name: "origin", URLs: []string{remote.URL}})
	var refs []*plumbing.Reference
	err := withAuth(remote, func(auth transport.AuthMethod) error {
		var err error
		refs, err = r.ListContext(ctx, &git.ListOptions{Auth: auth, PeelingOption: git.AppendPeeled, CABundle: trustedCA()})
		return err
	})
	if err != nil {
		return nil, fetchError(err)
	}
	out := make(map[string]string, len(refs))
	for _, ref := range refs {
		if ref.Type() != plumbing.HashReference {
			continue
		}
		name := ref.Name().String()
		// A peeled annotated tag (refs/tags/x^{}) names the commit.
		if base, peeled := strings.CutSuffix(name, "^{}"); peeled {
			out[base] = ref.Hash().String()
			continue
		}
		if _, set := out[name]; !set {
			out[name] = ref.Hash().String()
		}
	}
	return out, nil
}

// Head returns the commit a branch points at.
func Head(ctx context.Context, remote Remote, branch string) (string, error) {
	refs, err := ListRefs(ctx, remote)
	if err != nil {
		return "", err
	}
	commit, ok := refs["refs/heads/"+branch]
	if !ok {
		return "", fmt.Errorf("%w: branch %q", ErrRefNotFound, branch)
	}
	return commit, nil
}

// Fetch fetches the tree at ref with depth 1 into memory (PRF-008) and
// returns its PCD files.
func Fetch(ctx context.Context, remote Remote, ref Target) (Snapshot, error) {
	if err := CheckRemoteURL(remote.URL); err != nil {
		return Snapshot{}, err
	}
	var spec config.RefSpec
	const target = "refs/pcd/target"
	switch {
	case ref.Commit != "":
		if !plumbing.IsHash(ref.Commit) {
			return Snapshot{}, fmt.Errorf("%w: %q is not a full commit hash", ErrRefNotFound, ref.Commit)
		}
		spec = config.RefSpec(strings.ToLower(ref.Commit) + ":" + target)
	case ref.Tag != "":
		spec = config.RefSpec("+refs/tags/" + ref.Tag + ":" + target)
	case ref.Branch != "":
		spec = config.RefSpec("+refs/heads/" + ref.Branch + ":" + target)
	default:
		return Snapshot{}, fmt.Errorf("%w: no ref given", ErrRefNotFound)
	}
	repo, err := git.Init(memory.NewStorage(), nil)
	if err != nil {
		return Snapshot{}, err
	}
	origin, err := repo.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{remote.URL}})
	if err != nil {
		return Snapshot{}, err
	}
	err = withAuth(remote, func(auth transport.AuthMethod) error {
		return origin.FetchContext(ctx, &git.FetchOptions{
			RefSpecs: []config.RefSpec{spec}, Depth: 1, Auth: auth, Tags: git.NoTags, CABundle: trustedCA(),
		})
	})
	hash := plumbing.ZeroHash
	if errors.Is(err, git.ErrExactSHA1NotSupported) {
		// The server does not allow fetching a commit by hash
		// (uploadpack.allowReachableSHA1InWant; GitHub and GitLab do). Fall
		// back to the full history of its branches and tags, which still
		// stays in memory.
		err = withAuth(remote, func(auth transport.AuthMethod) error {
			return origin.FetchContext(ctx, &git.FetchOptions{
				RefSpecs: []config.RefSpec{"+refs/heads/*:refs/remotes/origin/*", "+refs/tags/*:refs/tags/*"}, Auth: auth, Tags: git.NoTags,
				CABundle: trustedCA(),
			})
		})
		hash = plumbing.NewHash(strings.ToLower(ref.Commit))
	}
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return Snapshot{}, fmt.Errorf("fetch %s: %w", ref, fetchError(err))
	}
	if hash.IsZero() {
		resolved, err := repo.Reference(plumbing.ReferenceName(target), true)
		if err != nil {
			return Snapshot{}, fmt.Errorf("%w: %s", ErrRefNotFound, ref)
		}
		hash = resolved.Hash()
	}
	commit, err := commitOf(repo, hash)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: %s", ErrRefNotFound, ref)
	}
	files, err := pcdFiles(commit)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Commit: commit.Hash.String(), Files: files}, nil
}

// commitOf peels an annotated tag to its commit.
func commitOf(repo *git.Repository, hash plumbing.Hash) (*object.Commit, error) {
	if tag, err := repo.TagObject(hash); err == nil {
		return tag.Commit()
	}
	return repo.CommitObject(hash)
}

func fetchError(err error) error {
	switch {
	case errors.Is(err, ErrAuthRequired):
		return err
	case errors.Is(err, transport.ErrRepositoryNotFound):
		return fmt.Errorf("%w: %v", ErrRefNotFound, err)
	case errors.Is(err, git.NoMatchingRefSpecError{}), errors.Is(err, plumbing.ErrReferenceNotFound),
		errors.Is(err, plumbing.ErrObjectNotFound):
		return fmt.Errorf("%w: %v", ErrRefNotFound, err)
	}
	var noMatch git.NoMatchingRefSpecError
	if errors.As(err, &noMatch) {
		return fmt.Errorf("%w: %v", ErrRefNotFound, err)
	}
	return err
}

// IsPCDPath reports whether a tree path belongs to the stored PCD tree.
func IsPCDPath(p string) bool {
	dir, name := path.Split(p)
	switch dir {
	case "":
		return name == "pcd.json" || strings.HasPrefix(strings.ToUpper(name), "README") ||
			strings.HasPrefix(strings.ToUpper(name), "LICENSE") || strings.HasPrefix(strings.ToUpper(name), "NOTICE")
	case "ops/", "tweaks/":
		return strings.HasSuffix(name, ".sql")
	}
	return false
}

func pcdFiles(commit *object.Commit) (map[string][]byte, error) {
	tree, err := commit.Tree()
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	total := 0
	err = tree.Files().ForEach(func(f *object.File) error {
		if !IsPCDPath(f.Name) || !f.Mode.IsFile() {
			return nil
		}
		if f.Size > maxFileBytes || len(files) >= maxTreeFiles {
			return fmt.Errorf("%w: %s", ErrTreeTooLarge, f.Name)
		}
		total += int(f.Size)
		if total > maxTreeBytes {
			return ErrTreeTooLarge
		}
		reader, err := f.Reader()
		if err != nil {
			return err
		}
		defer reader.Close()
		content, err := io.ReadAll(io.LimitReader(reader, maxFileBytes+1))
		if err != nil {
			return err
		}
		files[f.Name] = content
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}
