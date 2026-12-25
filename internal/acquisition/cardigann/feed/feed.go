// Package feed downloads a Cardigann definition feed at one pinned commit and
// validates its files (03-acquisition §4.3). Definitions are fetched at
// runtime and never embedded or redistributed (ACQ-038).
package feed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/httpx"
)

const (
	MaxFiles       = 2048
	MaxFileBytes   = 1 << 20
	MaxTreeBytes   = 64 << 20
	MaxArchiveSize = 64 << 20  // compressed download
	maxScanBytes   = 512 << 20 // decompressed archive bytes read while scanning
)

var (
	ErrSource   = errors.New("definition feed source is invalid")
	ErrArchive  = errors.New("definition archive is malformed or exceeds limits")
	ErrTree     = errors.New("definition files do not match the pinned Git tree")
	ErrNotFound = errors.New("definition feed path not found in archive")

	hexID      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	githubRepo = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)$`)
	feedPath   = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)
)

// Source names one pinned, flat directory of a GitHub repository.
type Source struct {
	RepoURL string // https://github.com/<owner>/<repo>
	Path    string // directory inside the repository, e.g. definitions/v11
	Commit  string // full commit SHA-1
	Tree    string // Git tree object ID of Path at Commit, obtained independently
}

// Validate checks the source shape before any request is made.
func (s Source) Validate() error {
	if !githubRepo.MatchString(s.RepoURL) || !feedPath.MatchString(s.Path) || strings.Contains(s.Path, "..") ||
		!hexID.MatchString(s.Commit) || !hexID.MatchString(s.Tree) {
		return ErrSource
	}
	return nil
}

// ArchiveURL is the commit tarball. It is addressed by commit, never by a
// branch, so the bytes cannot move under a pin (ACQ-045).
func (s Source) ArchiveURL(origin string) (*url.URL, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	m := githubRepo.FindStringSubmatch(s.RepoURL)
	base, err := url.Parse(origin)
	if err != nil || base.Host == "" {
		return nil, ErrSource
	}
	return base.JoinPath(m[1], m[2], "tar.gz", s.Commit), nil
}

// File is one regular file of the feed directory, in Git name order.
type File struct {
	Name       string
	Executable bool
	Data       []byte
}

// DefaultOrigin serves GitHub commit tarballs.
const DefaultOrigin = "https://codeload.github.com"

// Fetch downloads the commit tarball through client, extracts only the
// direct children of s.Path and verifies them against s.Tree.
func Fetch(ctx context.Context, client *httpx.Client, origin string, s Source) ([]File, error) {
	target, err := s.ArchiveURL(origin)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("definition archive: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxArchiveSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxArchiveSize {
		return nil, ErrArchive
	}
	files, err := Extract(bytes.NewReader(data), s.Path)
	if err != nil {
		return nil, err
	}
	if err := Verify(files, s.Tree); err != nil {
		return nil, err
	}
	return files, nil
}

// Extract reads a GitHub commit tarball (one top-level directory) and returns
// the regular files directly inside dir. Links, devices and nested
// directories in dir are rejected, because the pinned tree must be flat.
func Extract(r io.Reader, dir string) ([]File, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, ErrArchive
	}
	defer gz.Close()
	tr := tar.NewReader(io.LimitReader(gz, maxScanBytes))
	var files []File
	total, top, found := 0, "", false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, ErrArchive
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		name := strings.TrimSuffix(h.Name, "/")
		first, rest, _ := strings.Cut(name, "/")
		if top == "" {
			top = first
		}
		if first != top || path.Clean(name) != name {
			return nil, ErrArchive
		}
		parent, base := path.Split(rest)
		if rest == dir && h.Typeflag == tar.TypeDir {
			found = true
			continue
		}
		if strings.TrimSuffix(parent, "/") != dir {
			if strings.HasPrefix(rest, dir+"/") {
				// Something nested below the feed directory.
				return nil, ErrArchive
			}
			continue
		}
		found = true
		if h.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("%w: %q is not a regular file", ErrArchive, base)
		}
		if len(files) == MaxFiles || h.Size > MaxFileBytes {
			return nil, ErrArchive
		}
		data, err := io.ReadAll(io.LimitReader(tr, MaxFileBytes+1))
		if err != nil || len(data) > MaxFileBytes {
			return nil, ErrArchive
		}
		if total += len(data); total > MaxTreeBytes {
			return nil, ErrArchive
		}
		files = append(files, File{Name: base, Executable: h.Mode&0o100 != 0, Data: data})
	}
	if !found {
		return nil, ErrNotFound
	}
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Name, b.Name) })
	return files, nil
}

// TreeID computes the Git tree object ID of a flat directory of files. The
// files must be sorted by name.
func TreeID(files []File) string {
	var tree bytes.Buffer
	for _, f := range files {
		mode := "100644"
		if f.Executable {
			mode = "100755"
		}
		fmt.Fprintf(&tree, "%s %s%c", mode, f.Name, 0)
		tree.Write(objectID("blob", f.Data))
	}
	return hex.EncodeToString(objectID("tree", tree.Bytes()))
}

// Verify checks files against the expected Git tree object ID.
func Verify(files []File, expected string) error {
	if !hexID.MatchString(expected) || !slices.IsSortedFunc(files, func(a, b File) int { return strings.Compare(a.Name, b.Name) }) {
		return ErrTree
	}
	if TreeID(files) != expected {
		return ErrTree
	}
	return nil
}

func objectID(kind string, data []byte) []byte {
	h := sha1.New()
	fmt.Fprintf(h, "%s %d%c", kind, len(data), 0)
	h.Write(data)
	return h.Sum(nil)
}
