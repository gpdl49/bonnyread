package pcd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// UpstreamSchemaURL is the canonical form of the upstream PCD schema
// repository (07-profiles §2).
const UpstreamSchemaURL = "https://github.com/dictionarry-hub/schema"

// schemaURLAliases admits other spellings of the upstream schema
// repository; tests point it at a local repository.
var schemaURLAliases = map[string]bool{}

// CompatibilityLevel is the Profilarr major version bonnyread replays like
// (PRF-006, OPN-060).
const CompatibilityLevel = 2

// SupportedSchemaMajor is the upstream schema major bonnyread decodes
// (PRF-004: ^1.1).
const SupportedSchemaMajor = 1

// ErrIncompatible reports a manifest bonnyread must not pull: an
// unsupported schema major, a Profilarr minimum beyond the compatibility
// level, or a dependency it does not know (PRF-005, PRF-006). The pull is
// blocked and the previous pin stays in effect.
var ErrIncompatible = errors.New("unsupported PCD manifest")

// Manifest is the part of pcd.json the pull reads.
type Manifest struct {
	Name         string            `json:"name"`
	Version      string            `json:"version"`
	Description  string            `json:"description"`
	License      string            `json:"license"`
	Dependencies map[string]string `json:"dependencies"`
	Profilarr    struct {
		MinimumVersion string `json:"minimum_version"`
	} `json:"profilarr"`
}

// Dependency is one resolved schema dependency, applied before the
// database's own ops (PRF-002).
type Dependency struct {
	// URL is the canonical repository URL; FetchURL is the URL as written.
	URL      string
	FetchURL string
	// Spec is the version or range from pcd.json; Tag is what it resolved to.
	Spec   string
	Tag    string
	Commit string
}

// ParseManifest reads pcd.json.
func ParseManifest(content []byte) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(content, &m); err != nil {
		return Manifest{}, fmt.Errorf("%w: pcd.json is not valid JSON: %v", ErrIncompatible, err)
	}
	if strings.TrimSpace(m.Name) == "" {
		return Manifest{}, fmt.Errorf("%w: pcd.json has no name", ErrIncompatible)
	}
	return m, nil
}

// CanonicalRepoURL lower-cases the host and path and drops a trailing
// slash or .git, so different spellings of one repository compare equal.
func CanonicalRepoURL(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".git")
	return strings.ToLower(s)
}

// Check applies the compatibility gate (PRF-004 to PRF-006) and returns the
// schema dependency to resolve. A non-schema dependency, such as the
// extension schema (PRF-067, OPN-133), is not supported yet.
func (m Manifest) Check() (Dependency, error) {
	if v := strings.TrimSpace(m.Profilarr.MinimumVersion); v != "" {
		parsed, ok := parseVersion(v)
		if !ok {
			return Dependency{}, fmt.Errorf("%w: profilarr.minimum_version %q is not a version", ErrIncompatible, v)
		}
		if parsed[0] > CompatibilityLevel {
			return Dependency{}, fmt.Errorf("%w: it needs Profilarr %s; bonnyread is compatible with Profilarr %d",
				ErrIncompatible, v, CompatibilityLevel)
		}
	}
	var schema *Dependency
	for _, url := range slices.Sorted(func(yield func(string) bool) {
		for k := range m.Dependencies {
			if !yield(k) {
				return
			}
		}
	}) {
		spec := strings.TrimSpace(m.Dependencies[url])
		if canonical := CanonicalRepoURL(url); canonical != UpstreamSchemaURL && !schemaURLAliases[canonical] {
			return Dependency{}, fmt.Errorf("%w: dependency %s is not supported (only the upstream schema is)", ErrIncompatible, url)
		}
		r, ok := parseRange(spec)
		if !ok {
			return Dependency{}, fmt.Errorf("%w: schema dependency version %q is not a version or caret range", ErrIncompatible, spec)
		}
		if r.min[0] != SupportedSchemaMajor {
			return Dependency{}, fmt.Errorf("%w: schema major %d is not supported (bonnyread reads ^%d.1)", ErrIncompatible, r.min[0], SupportedSchemaMajor)
		}
		schema = &Dependency{URL: UpstreamSchemaURL, FetchURL: url, Spec: spec}
	}
	if schema == nil {
		return Dependency{}, fmt.Errorf("%w: pcd.json declares no schema dependency", ErrIncompatible)
	}
	return *schema, nil
}

// ResolveTag picks the tag a dependency spec names: the exact version, or
// the highest tag in the caret range (PRF-004). refs is ListRefs output.
func ResolveTag(spec string, refs map[string]string) (tag, commit string, err error) {
	r, ok := parseRange(spec)
	if !ok {
		return "", "", fmt.Errorf("%w: %q is not a version or caret range", ErrIncompatible, spec)
	}
	var best version
	found := false
	for name, hash := range refs {
		t, isTag := strings.CutPrefix(name, "refs/tags/")
		if !isTag {
			continue
		}
		v, ok := parseVersion(strings.TrimPrefix(t, "v"))
		if !ok || !r.contains(v) {
			continue
		}
		if !found || v.compare(best) > 0 || v.compare(best) == 0 && t < tag {
			best, tag, commit, found = v, t, hash, true
		}
	}
	if !found {
		return "", "", fmt.Errorf("%w: no tag matches %q", ErrRefNotFound, spec)
	}
	return tag, commit, nil
}

// ResolveDependency resolves a dependency's tag against the remote.
func ResolveDependency(ctx context.Context, dep Dependency, token string) (Dependency, error) {
	refs, err := ListRefs(ctx, Remote{URL: dep.FetchURL, Token: token})
	if err != nil {
		return Dependency{}, err
	}
	dep.Tag, dep.Commit, err = ResolveTag(dep.Spec, refs)
	return dep, err
}

type version [3]int

func parseVersion(s string) (version, bool) {
	var v version
	parts := strings.Split(s, ".")
	if len(parts) < 1 || len(parts) > 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || strconv.Itoa(n) != p {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func (v version) compare(o version) int {
	for i := range v {
		if v[i] != o[i] {
			if v[i] < o[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// versionRange is an exact version or a caret range.
type versionRange struct {
	min   version
	exact bool
}

func parseRange(s string) (versionRange, bool) {
	caret := strings.HasPrefix(s, "^")
	v, ok := parseVersion(strings.TrimPrefix(strings.TrimPrefix(s, "^"), "v"))
	if !ok {
		return versionRange{}, false
	}
	return versionRange{min: v, exact: !caret}, true
}

func (r versionRange) contains(v version) bool {
	if r.exact {
		return v == r.min
	}
	return v[0] == r.min[0] && v.compare(r.min) >= 0
}

// AllowLocalRemotesForTests admits file:// remotes and treats schemaURL as
// the upstream schema repository. Only tests call it.
func AllowLocalRemotesForTests(schemaURL string) {
	allowFileRemotes = true
	schemaURLAliases[CanonicalRepoURL(schemaURL)] = true
}
