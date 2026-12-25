// Package feed downloads a Cardigann definition feed at a pinned commit and
// verifies it against the Git tree ID of the feed directory (ACQ-045, OPN-001).
//
// Definitions are never embedded or distributed by the project (ACQ-038):
// each installation fetches the commit tarball at runtime and stores the
// verified bodies in its own database (ACQ-039).
package feed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1" //nolint:gosec // Git object IDs are SHA-1.
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/httpx"
)

// The P1 feed (OPN-001): Prowlarr/Indexers definitions/v11 at the commit
// recorded in docs/verification/duplication-and-sizing.md. Tree is the Git tree
// ID of definitions/v11 at that commit, obtained from the trusted full commit.
const (
	DefaultName          = "prowlarr-indexers"
	DefaultRepository    = "https://github.com/Prowlarr/Indexers"
	DefaultPath          = "definitions/v11"
	DefaultSchemaVersion = 11
	DefaultCommit        = "223d3b12ee8504ae5175746c6a2ce95a475e5951"
	DefaultTree          = "5bf55e6be5285eddc48cfbaccc5ff4a5c0da8800"

	// Tarballs come from codeload, which serves GitHub archive downloads.
	DefaultArchiveBase = "https://codeload.github.com"
)

// Limits bound a fetched feed. The archive limit applies to the compressed
// download; the others to the extracted feed directory.
const (
	MaxArchiveBytes = 32 << 20
	MaxFiles        = 2048
	MaxFileBytes    = 1 << 20
	MaxTreeBytes    = 64 << 20
)

// SupportedSchemaVersions is the engine's schema-version gate (ACQ-047).
var SupportedSchemaVersions = []int{11}

var (
	ErrPin      = errors.New("feed pin must be a full 40-character commit and tree ID")
	ErrArchive  = errors.New("feed archive is malformed or exceeds its limits")
	ErrTree     = errors.New("feed directory does not match the pinned Git tree")
	ErrCommit   = errors.New("feed archive does not belong to the pinned commit")
	ErrNotFound = errors.New("feed commit or path not found")
)

// Pin identifies an immutable feed revision: the full commit and the Git tree
// ID of the feed path at that commit.
type Pin struct {
	Commit string `json:"commit"`
	Tree   string `json:"tree"`
}

func (p Pin) Validate() error {
	if !fullObjectID(p.Commit) || !fullObjectID(p.Tree) {
		return ErrPin
	}
	return nil
}

func fullObjectID(s string) bool {
	if len(s) != 2*sha1.Size || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// File is one regular file of the feed directory, in Git name order.
type File struct {
	Name       string
	Data       []byte
	Executable bool
}

// Source names a GitHub repository and the feed directory inside it.
type Source struct {
	Repository string // https://github.com/<owner>/<repo>
	Path       string // flat directory, e.g. definitions/v11
	// ArchiveBase overrides DefaultArchiveBase, for tests.
	ArchiveBase string
}

// ArchiveURL is the commit tarball URL for the pin.
func (s Source) ArchiveURL(commit string) (*url.URL, error) {
	repo, err := url.Parse(s.Repository)
	if err != nil || repo.Scheme != "https" || !strings.EqualFold(repo.Host, "github.com") ||
		repo.User != nil || repo.RawQuery != "" || repo.Fragment != "" {
		return nil, errors.New("feed repository must be an https://github.com/<owner>/<repo> URL")
	}
	parts := strings.Split(strings.Trim(repo.Path, "/"), "/")
	if len(parts) != 2 || !segment(parts[0]) || !segment(strings.TrimSuffix(parts[1], ".git")) {
		return nil, errors.New("feed repository must be an https://github.com/<owner>/<repo> URL")
	}
	base := s.ArchiveBase
	if base == "" {
		base = DefaultArchiveBase
	}
	target, err := url.Parse(base)
	if err != nil || (target.Scheme != "https" && target.Scheme != "http") || target.Host == "" {
		return nil, errors.New("feed archive base must be an HTTP(S) URL")
	}
	return target.JoinPath(parts[0], strings.TrimSuffix(parts[1], ".git"), "tar.gz", commit), nil
}

func segment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\?#%")
}

func (s Source) cleanPath() (string, error) {
	p := path.Clean(strings.Trim(s.Path, "/"))
	if p == "." || p == "" || strings.HasPrefix(p, "../") || p == ".." {
		return "", errors.New("feed path must name a directory inside the repository")
	}
	return p, nil
}

// NewClient returns the shared-egress HTTP client for feed downloads. The
// proxy comes from the outbound settings (12-platform egress_proxy).
func NewClient(proxy *httpx.Proxy, metrics *httpx.Metrics) (*httpx.Client, error) {
	return httpx.New(httpx.Policy{
		Purpose: "definitions", Host: "codeload.github.com", Class: httpx.AdminConfigured,
		Timeout: 2 * time.Minute, MaxResponseBytes: MaxArchiveBytes, MaxRedirects: 0,
		Proxy: proxy, EnvironmentProxy: proxy == nil, Metrics: metrics,
		UserAgent: "bonnyread (+https://github.com/gpdl49/bonnyread)",
	})
}

// Fetch downloads the commit tarball, extracts the flat feed directory and
// verifies it against pin.Tree. It returns the files in Git name order.
func Fetch(ctx context.Context, client *httpx.Client, source Source, pin Pin) ([]File, error) {
	if err := pin.Validate(); err != nil {
		return nil, err
	}
	target, err := source.ArchiveURL(pin.Commit)
	if err != nil {
		return nil, err
	}
	dir, err := source.cleanPath()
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
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, ErrNotFound
	default:
		return nil, fmt.Errorf("feed archive request returned HTTP %d", resp.StatusCode)
	}
	files, err := Extract(io.LimitReader(resp.Body, MaxArchiveBytes+1), pin.Commit, dir)
	if err != nil {
		return nil, err
	}
	if TreeID(files) != pin.Tree {
		return nil, ErrTree
	}
	return files, nil
}

// Extract reads a GitHub commit tarball and returns the regular files directly
// inside dir. The archive's single top-level directory and its pax commit
// comment must match commit. Subdirectories, links and other entry types
// inside dir fail, because the tree check covers a flat directory only.
func Extract(r io.Reader, commit, dir string) ([]File, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, ErrArchive
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var (
		files   []File
		total   int
		root    string
		comment string
		found   bool
	)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, ErrArchive
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			comment = h.PAXRecords["comment"]
			continue
		}
		name := strings.TrimPrefix(h.Name, "./")
		top, rest, _ := strings.Cut(name, "/")
		if root == "" {
			root = top
		} else if top != root {
			return nil, ErrArchive
		}
		rel, inside := strings.CutPrefix(rest, dir+"/")
		if rest == dir || rest == dir+"/" {
			found = true
			continue
		}
		if !inside {
			continue
		}
		found = true
		if strings.Contains(strings.TrimSuffix(rel, "/"), "/") || h.Typeflag != tar.TypeReg || rel == "" {
			return nil, ErrArchive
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
		files = append(files, File{Name: rel, Data: data, Executable: h.Mode&0o100 != 0})
	}
	if comment != "" && comment != commit {
		return nil, ErrCommit
	}
	if !found {
		return nil, ErrNotFound
	}
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Name, b.Name) })
	for i := 1; i < len(files); i++ {
		if files[i].Name == files[i-1].Name {
			return nil, ErrArchive
		}
	}
	return files, nil
}

// TreeID is the hex Git tree object ID of a flat directory of files that are
// already in Git name order.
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

func objectID(kind string, data []byte) []byte {
	h := sha1.New() //nolint:gosec // Git object IDs are SHA-1.
	fmt.Fprintf(h, "%s %d%c", kind, len(data), 0)
	h.Write(data)
	return h.Sum(nil)
}
