// Package mappings downloads the runtime mapping datasets of 08-metadata
// (MET-025 to MET-033): the community scene-mapping dataset and the Fribb
// and Anime-Lists anime id lists. Each dataset is one file of a GitHub
// repository. A job resolves the followed ref (or the administrator's pin)
// through the GitHub API, reads the Git blob ID the commit's tree names for
// the file, downloads the file at that commit, checks it against the blob ID,
// records its sha256 and stores the parsed records in the database. Nothing
// is embedded in the binary or shipped in release artefacts (MET-028), and
// services.sonarr.tv is never contacted (MET-026).
//
// It reuses the GitHub ref and tree resolution of the Cardigann definition
// feeds (internal/domain/acquisition/cardigann/feed).
package mappings

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

const (
	// DefaultRawOrigin serves repository files by commit.
	DefaultRawOrigin = "https://raw.githubusercontent.com"
	// MaxFileBytes bounds one dataset file. The Fribb full list is about
	// 7.5 MiB.
	MaxFileBytes = 64 << 20
)

var (
	// ErrSource reports a repository URL, path or pin bonnyread does not fetch.
	ErrSource = errors.New("mapping dataset source is invalid")
	// ErrBlob reports downloaded bytes that are not the pinned file.
	ErrBlob = errors.New("mapping dataset file does not match the pinned Git blob")
	// ErrSHA256 reports a file whose sha256 differs from the pinned one.
	ErrSHA256 = errors.New("mapping dataset file does not match the pinned sha256")
	// ErrNotConfigured reports a dataset without a repository.
	ErrNotConfigured = errors.New("mapping dataset has no repository")

	githubRepo = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)$`)
	filePath   = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)
	hexCommit  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	hexSHA256  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Source names one file of a GitHub repository at a ref or a pinned commit.
type Source struct {
	RepoURL string // https://github.com/<owner>/<repo>
	Path    string // file path in the repository
	Ref     string // followed branch or tag
	Commit  string // pinned commit; overrides Ref when set
	SHA256  string // optional expected sha256 of the pinned file
}

// Validate checks the source shape before any request is made.
func (s Source) Validate() error {
	switch {
	case s.RepoURL == "":
		return ErrNotConfigured
	case !githubRepo.MatchString(s.RepoURL), !filePath.MatchString(s.Path), strings.Contains(s.Path, ".."):
		return ErrSource
	case s.Commit != "" && !hexCommit.MatchString(s.Commit):
		return ErrSource
	case s.Commit == "" && s.Ref == "":
		return ErrSource
	case s.SHA256 != "" && !hexSHA256.MatchString(s.SHA256):
		return ErrSource
	}
	return nil
}

// ValidRepoURL reports whether raw is a repository URL datasets accept.
func ValidRepoURL(raw string) bool { return githubRepo.MatchString(raw) }

// ValidPath reports whether p is a file path datasets accept.
func ValidPath(p string) bool { return filePath.MatchString(p) && !strings.Contains(p, "..") }

// ValidCommit reports whether c is a full lowercase commit hash.
func ValidCommit(c string) bool { return hexCommit.MatchString(c) }

// ValidSHA256 reports whether s is a lowercase hex sha256.
func ValidSHA256(s string) bool { return hexSHA256.MatchString(s) }

// Pin is the commit and Git blob ID of the dataset file.
type Pin struct{ Commit, Blob string }

// File is a downloaded and verified dataset file.
type File struct {
	Pin
	SHA256 string
	Data   []byte
}

// Fetcher talks to the GitHub API and the raw file origin.
type Fetcher struct {
	API, Raw             *httpx.Client
	APIOrigin, RawOrigin string
}

// Resolve returns the commit and blob ID of the file without downloading it.
func (f Fetcher) Resolve(ctx context.Context, s Source) (Pin, error) {
	if err := s.Validate(); err != nil {
		return Pin{}, err
	}
	ref := s.Ref
	if s.Commit != "" {
		ref = s.Commit
	}
	head, err := feed.ResolveRef(ctx, f.API, f.APIOrigin, s.RepoURL, ref)
	if err != nil {
		return Pin{}, err
	}
	if s.Commit != "" && head.Commit != s.Commit {
		return Pin{}, fmt.Errorf("%w: the repository has no commit %s", feed.ErrRef, s.Commit)
	}
	blob, err := feed.FileBlob(ctx, f.API, f.APIOrigin, s.RepoURL, head.RootTree, s.Path)
	if err != nil {
		return Pin{}, err
	}
	return Pin{Commit: head.Commit, Blob: blob}, nil
}

// Download fetches the file at pin.Commit and verifies it against pin.Blob
// and, when set, s.SHA256.
func (f Fetcher) Download(ctx context.Context, s Source, pin Pin) (File, error) {
	if err := s.Validate(); err != nil {
		return File{}, err
	}
	m := githubRepo.FindStringSubmatch(s.RepoURL)
	base, err := url.Parse(f.RawOrigin)
	if err != nil || base.Host == "" || !hexCommit.MatchString(pin.Commit) || !hexCommit.MatchString(pin.Blob) {
		return File{}, ErrSource
	}
	target := base.JoinPath(append([]string{m[1], m[2], pin.Commit}, strings.Split(s.Path, "/")...)...)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return File{}, err
	}
	resp, err := f.Raw.Do(req)
	if err != nil {
		return File{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return File{}, fmt.Errorf("mapping dataset download: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxFileBytes+1))
	if err != nil {
		return File{}, err
	}
	if len(data) > MaxFileBytes {
		return File{}, fmt.Errorf("mapping dataset file exceeds %d bytes", MaxFileBytes)
	}
	if feed.BlobID(data) != pin.Blob {
		return File{}, ErrBlob
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	if s.SHA256 != "" && digest != s.SHA256 {
		return File{}, ErrSHA256
	}
	return File{Pin: pin, SHA256: digest, Data: data}, nil
}
