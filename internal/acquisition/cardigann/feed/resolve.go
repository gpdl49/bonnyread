package feed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/gpdl49/bonnyread/internal/httpx"
)

// DefaultAPIOrigin serves the GitHub REST API.
const DefaultAPIOrigin = "https://api.github.com"

// MaxAPIBytes bounds one GitHub API response.
const MaxAPIBytes = 8 << 20

// ErrRef reports that a followed ref could not be resolved.
var ErrRef = errors.New("definition feed ref could not be resolved")

var refName = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_./-]*$`)

// Head is the commit a ref points at.
type Head struct{ Commit, RootTree string }

// ResolveRef asks the GitHub API which commit ref points at (ACQ-045 step 1).
func ResolveRef(ctx context.Context, client *httpx.Client, origin, repoURL, ref string) (Head, error) {
	if !refName.MatchString(ref) || strings.Contains(ref, "..") {
		return Head{}, ErrSource
	}
	// The list form omits the changed files, so it stays small.
	var commits []struct {
		SHA    string `json:"sha"`
		Commit struct {
			Tree struct {
				SHA string `json:"sha"`
			} `json:"tree"`
		} `json:"commit"`
	}
	err := apiGet(ctx, client, origin, repoURL, url.Values{"sha": {ref}, "per_page": {"1"}}, &commits, "commits")
	if err != nil {
		return Head{}, err
	}
	if len(commits) != 1 || !hexID.MatchString(commits[0].SHA) || !hexID.MatchString(commits[0].Commit.Tree.SHA) {
		return Head{}, ErrRef
	}
	return Head{Commit: commits[0].SHA, RootTree: commits[0].Commit.Tree.SHA}, nil
}

// PathTree returns the Git tree ID of path below rootTree, one level at a time.
func PathTree(ctx context.Context, client *httpx.Client, origin, repoURL, rootTree, path string) (string, error) {
	if !feedPath.MatchString(path) || !hexID.MatchString(rootTree) {
		return "", ErrSource
	}
	current := rootTree
	for part := range strings.SplitSeq(path, "/") {
		var listing struct {
			Truncated bool `json:"truncated"`
			Tree      []struct {
				Path string `json:"path"`
				Type string `json:"type"`
				SHA  string `json:"sha"`
			} `json:"tree"`
		}
		if err := apiGet(ctx, client, origin, repoURL, nil, &listing, "git", "trees", current); err != nil {
			return "", err
		}
		next := ""
		for _, entry := range listing.Tree {
			if entry.Path == part && entry.Type == "tree" {
				next = entry.SHA
			}
		}
		if !hexID.MatchString(next) {
			return "", ErrNotFound
		}
		current = next
	}
	return current, nil
}

func apiGet(ctx context.Context, client *httpx.Client, origin, repoURL string, query url.Values, out any, path ...string) error {
	m := githubRepo.FindStringSubmatch(repoURL)
	base, err := url.Parse(origin)
	if m == nil || err != nil || base.Host == "" {
		return ErrSource
	}
	target := base.JoinPath(append([]string{"repos", m[1], m[2]}, path...)...)
	target.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: GitHub API HTTP %d", ErrRef, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, MaxAPIBytes)).Decode(out); err != nil {
		return ErrRef
	}
	return nil
}
