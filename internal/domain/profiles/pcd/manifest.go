package pcd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// UpstreamSchemaURL is the canonical form of the upstream PCD schema
// repository (07-profiles §2).
const UpstreamSchemaURL = "https://github.com/dictionarry-hub/schema"

// ExtensionSchemaURL is the canonical form of bonnyread's extension schema
// repository (PRF-067, OPN-133).
const ExtensionSchemaURL = "https://github.com/gpdl49/bonnyread-pcd"

// SupportedExtensionMajor is the extension schema major bonnyread decodes.
const SupportedExtensionMajor = 0

// schemaURLAliases and extensionURLAliases admit other spellings of the
// upstream and extension schema repositories; tests point them at local
// repositories.
var schemaURLAliases, extensionURLAliases = map[string]bool{}, map[string]bool{}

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
// upstream schema dependency to resolve, and the extension schema
// dependency when the manifest declares it (PRF-067). Any other dependency
// is refused.
func (m Manifest) Check() (Dependency, *Dependency, error) {
	if v := strings.TrimSpace(m.Profilarr.MinimumVersion); v != "" {
		parsed, ok := parseVersion(v)
		if !ok {
			return Dependency{}, nil, fmt.Errorf("%w: profilarr.minimum_version %q is not a version", ErrIncompatible, v)
		}
		if parsed[0] > CompatibilityLevel {
			return Dependency{}, nil, fmt.Errorf("%w: it needs Profilarr %s; bonnyread is compatible with Profilarr %d",
				ErrIncompatible, v, CompatibilityLevel)
		}
	}
	var schema, extension *Dependency
	for _, url := range slices.Sorted(maps.Keys(m.Dependencies)) {
		spec := strings.TrimSpace(m.Dependencies[url])
		canonical := CanonicalRepoURL(url)
		r, ok := parseRange(spec)
		switch {
		case canonical == UpstreamSchemaURL || schemaURLAliases[canonical]:
			if !ok {
				return Dependency{}, nil, fmt.Errorf("%w: schema dependency version %q is not a version or caret range", ErrIncompatible, spec)
			}
			if r.min[0] != SupportedSchemaMajor {
				return Dependency{}, nil, fmt.Errorf("%w: schema major %d is not supported (bonnyread reads ^%d.1)", ErrIncompatible, r.min[0], SupportedSchemaMajor)
			}
			schema = &Dependency{URL: UpstreamSchemaURL, FetchURL: url, Spec: spec}
		case canonical == ExtensionSchemaURL || extensionURLAliases[canonical]:
			if !ok {
				return Dependency{}, nil, fmt.Errorf("%w: extension schema version %q is not a version or caret range", ErrIncompatible, spec)
			}
			if r.min[0] != SupportedExtensionMajor {
				return Dependency{}, nil, fmt.Errorf("%w: extension schema major %d is not supported (bonnyread reads ^%d)", ErrIncompatible, r.min[0], SupportedExtensionMajor)
			}
			extension = &Dependency{URL: ExtensionSchemaURL, FetchURL: url, Spec: spec}
		default:
			return Dependency{}, nil, fmt.Errorf("%w: dependency %s is not supported (only the upstream schema and the bonnyread extension schema are)", ErrIncompatible, url)
		}
	}
	if schema == nil {
		return Dependency{}, nil, fmt.Errorf("%w: pcd.json declares no schema dependency", ErrIncompatible)
	}
	return *schema, extension, nil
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
	// As in semver, a 0.x caret range admits only patch releases.
	if r.min[0] == 0 && v[1] != r.min[1] {
		return false
	}
	return v[0] == r.min[0] && v.compare(r.min) >= 0
}

// AllowLocalRemotesForTests admits file:// remotes and treats schemaURL as
// the upstream schema repository. Only tests call it.
func AllowLocalRemotesForTests(schemaURL string) {
	allowFileRemotes = true
	schemaURLAliases[CanonicalRepoURL(schemaURL)] = true
}

// AllowExtensionRemoteForTests treats url as the extension schema
// repository. Only tests call it.
func AllowExtensionRemoteForTests(url string) {
	allowFileRemotes = true
	extensionURLAliases[CanonicalRepoURL(url)] = true
}
