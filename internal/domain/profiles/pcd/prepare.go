package pcd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdcodec"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// The prepare phase of a pull (07-profiles §5.1 steps 1 to 6): fetch,
// manifest and dependencies, compatibility gate, replay, decode and the
// rename selection. It holds no deployment-database lock.

// DependencyCache serves schema dependency trees stored per url@tag
// (PRF-011, PRF-018), so a dependency is fetched once per deployment.
type DependencyCache interface {
	LoadPcdDependency(ctx context.Context, url, tag string) (commit string, files map[string][]byte, ok bool, err error)
}

// Prepared is a decoded target commit, ready for the apply phase.
type Prepared struct {
	Commit     string
	Files      map[string][]byte
	Manifest   Manifest
	Dependency Dependency
	// DependencyFiles is the dependency tree at Dependency.Commit.
	DependencyFiles map[string][]byte
	// Extension is the extension schema dependency when the manifest
	// declares it (PRF-067), with its tree; nil means Profilarr-compatible.
	Extension      *Dependency
	ExtensionFiles map[string][]byte
	// AppliedOps is the manifest of the database's own op and tweak files
	// at Commit (PRF-019).
	AppliedOps []model.PcdAppliedOp
	Docs       []Doc
	Renames    []model.PcdRename
	Notices    []string
}

// Stage names the step a prepare failed in, for the pull record.
type Stage string

const (
	StageFetch    Stage = "fetch"
	StageManifest Stage = "manifest"
	StageReplay   Stage = "replay"
	StageDecode   Stage = "decode"
)

// PrepareError classifies a failed prepare: Blocked reports an incompatible
// manifest or a failing op (health update_blocked, PRF-024); otherwise the
// pull failed (health error) and is retried on the next schedule.
type PrepareError struct {
	Stage   Stage
	Blocked bool
	File    string
	Err     error
}

func (e *PrepareError) Error() string { return fmt.Sprintf("%s: %v", e.Stage, e.Err) }
func (e *PrepareError) Unwrap() error { return e.Err }

// Prepare fetches target from remote and decodes it. previous is the
// database's applied_ops, which select this pull's renames (PRF-029).
func Prepare(ctx context.Context, remote Remote, target Target, cache DependencyCache, previous []model.PcdAppliedOp) (*Prepared, error) {
	snap, err := Fetch(ctx, remote, target)
	if err != nil {
		return nil, &PrepareError{Stage: StageFetch, Err: err}
	}
	return PrepareSnapshot(ctx, snap, remote.Token, cache, previous)
}

// PrepareSnapshot decodes an already fetched or bundled tree.
func PrepareSnapshot(ctx context.Context, snap Snapshot, token string, cache DependencyCache, previous []model.PcdAppliedOp) (*Prepared, error) {
	raw, ok := snap.Files["pcd.json"]
	if !ok {
		return nil, &PrepareError{Stage: StageManifest, Blocked: true, Err: fmt.Errorf("%w: the tree has no pcd.json", ErrIncompatible)}
	}
	manifest, err := ParseManifest(raw)
	if err != nil {
		return nil, &PrepareError{Stage: StageManifest, Blocked: true, Err: err}
	}
	dep, ext, err := manifest.Check()
	if err != nil {
		return nil, &PrepareError{Stage: StageManifest, Blocked: true, Err: err}
	}
	depFiles, err := loadDependency(ctx, &dep, token, cache)
	if err != nil {
		return nil, err
	}
	var extFiles map[string][]byte
	if ext != nil {
		if extFiles, err = loadDependency(ctx, ext, token, cache); err != nil {
			return nil, err
		}
	}
	return prepareTree(ctx, snap, manifest, dep, depFiles, ext, extFiles, previous)
}

// PrepareOffline decodes a tree whose schema dependency is supplied, without
// any network access: the bundled snapshot on first boot (PRF-015). The
// supplied schema tag must satisfy the manifest's dependency range.
func PrepareOffline(ctx context.Context, snap Snapshot, schemaTag, schemaCommit string, schema map[string][]byte, previous []model.PcdAppliedOp) (*Prepared, error) {
	raw, ok := snap.Files["pcd.json"]
	if !ok {
		return nil, &PrepareError{Stage: StageManifest, Blocked: true, Err: fmt.Errorf("%w: the tree has no pcd.json", ErrIncompatible)}
	}
	manifest, err := ParseManifest(raw)
	if err != nil {
		return nil, &PrepareError{Stage: StageManifest, Blocked: true, Err: err}
	}
	dep, ext, err := manifest.Check()
	if err != nil {
		return nil, &PrepareError{Stage: StageManifest, Blocked: true, Err: err}
	}
	if ext != nil {
		return nil, &PrepareError{Stage: StageManifest, Blocked: true,
			Err: fmt.Errorf("%w: the extension schema is not bundled for offline use", ErrIncompatible)}
	}
	if _, _, err := ResolveTag(dep.Spec, map[string]string{"refs/tags/" + schemaTag: schemaCommit}); err != nil {
		return nil, &PrepareError{Stage: StageManifest, Blocked: true,
			Err: fmt.Errorf("%w: schema %s does not satisfy %q", ErrIncompatible, schemaTag, dep.Spec)}
	}
	dep.Tag, dep.Commit = schemaTag, schemaCommit
	return prepareTree(ctx, snap, manifest, dep, schema, nil, nil, previous)
}

func prepareTree(ctx context.Context, snap Snapshot, manifest Manifest, dep Dependency, depFiles map[string][]byte,
	ext *Dependency, extFiles map[string][]byte, previous []model.PcdAppliedOp) (*Prepared, error) {
	p := &Prepared{Commit: snap.Commit, Files: snap.Files, Manifest: manifest, Dependency: dep, DependencyFiles: depFiles,
		Extension: ext, ExtensionFiles: extFiles}

	var schemaOps, ownOps []OpFile
	for _, path := range OrderedOps(depFiles, "ops") {
		schemaOps = append(schemaOps, OpFile{Path: dep.URL + "@" + dep.Tag + ":" + path, Content: depFiles[path]})
	}
	// The extension schema applies after the upstream schema (PRF-067).
	if ext != nil {
		for _, path := range OrderedOps(extFiles, "ops") {
			schemaOps = append(schemaOps, OpFile{Path: ext.URL + "@" + ext.Tag + ":" + path, Content: extFiles[path]})
		}
	}
	for _, dir := range []string{"ops", "tweaks"} {
		for _, path := range OrderedOps(snap.Files, dir) {
			ownOps = append(ownOps, OpFile{Path: path, Content: snap.Files[path], Own: true})
			p.AppliedOps = append(p.AppliedOps, model.PcdAppliedOp{Path: path, SHA256: Hash(snap.Files[path])})
		}
	}
	scratch, err := Replay(ctx, schemaOps, ownOps)
	if err != nil {
		var replayErr *ReplayError
		if errors.As(err, &replayErr) {
			return nil, &PrepareError{Stage: StageReplay, Blocked: true, File: replayErr.File, Err: replayErr.Err}
		}
		return nil, &PrepareError{Stage: StageReplay, Err: err}
	}
	defer scratch.Close()
	decoded, err := Decode(ctx, scratch)
	if err != nil {
		return nil, &PrepareError{Stage: StageDecode, Err: err}
	}
	p.Docs, p.Notices = decoded.Docs, decoded.Notices
	p.Renames = selectRenames(scratch.Renames, previous, snap.Files)
	return p, nil
}

func loadDependency(ctx context.Context, dep *Dependency, token string, cache DependencyCache) (map[string][]byte, error) {
	resolved, err := ResolveDependency(ctx, *dep, token)
	if err != nil {
		// Offline: an exact version may still be cached.
		if cache != nil {
			if r, ok := parseRange(dep.Spec); ok && r.exact {
				tag := dep.Spec
				if commit, files, found, cacheErr := cache.LoadPcdDependency(ctx, dep.URL, tag); cacheErr == nil && found {
					dep.Tag, dep.Commit = tag, commit
					return files, nil
				}
			}
		}
		blocked := errors.Is(err, ErrIncompatible)
		return nil, &PrepareError{Stage: StageManifest, Blocked: blocked, Err: fmt.Errorf("resolve schema dependency: %w", err)}
	}
	*dep = resolved
	if cache != nil {
		commit, files, found, err := cache.LoadPcdDependency(ctx, dep.URL, dep.Tag)
		if err != nil {
			return nil, &PrepareError{Stage: StageManifest, Err: err}
		}
		if found && commit == dep.Commit {
			return files, nil
		}
	}
	snap, err := Fetch(ctx, Remote{URL: dep.FetchURL, Token: token}, Target{Tag: dep.Tag})
	if err != nil {
		return nil, &PrepareError{Stage: StageFetch, Err: fmt.Errorf("fetch schema dependency: %w", err)}
	}
	dep.Commit = snap.Commit
	return snap.Files, nil
}

// Hash is the hex SHA-256 of a file.
func Hash(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// tableKinds maps journaled tables to their aggregate kinds and, for the
// preset tables, their media kind. Renames in tables whose aggregates are
// not decoded are ignored.
var tableKinds = map[string]struct {
	aggregate merge.Aggregate
	preset    string
}{
	"regular_expressions":        {aggregate: merge.AggregateRegex},
	"custom_formats":             {aggregate: merge.AggregateCustomFormat},
	"quality_profiles":           {aggregate: merge.AggregateQualityProfile},
	"delay_profiles":             {aggregate: merge.AggregateDelayProfile},
	"radarr_naming":              {merge.AggregateNaming, pcdcodec.KindMovie},
	"sonarr_naming":              {merge.AggregateNaming, pcdcodec.KindTV},
	"radarr_media_settings":      {merge.AggregateMediaSettings, pcdcodec.KindMovie},
	"sonarr_media_settings":      {merge.AggregateMediaSettings, pcdcodec.KindTV},
	"radarr_quality_definitions": {merge.AggregateQualitySize, pcdcodec.KindMovie},
	"sonarr_quality_definitions": {merge.AggregateQualitySize, pcdcodec.KindTV},
}

// selectRenames keeps renames journaled in the database's own files that are
// new to this pull (not in previous by path and hash), composing chains
// (A→B→C is A→C) and dropping renames that end where they started
// (PRF-029).
func selectRenames(journal []Rename, previous []model.PcdAppliedOp, files map[string][]byte) []model.PcdRename {
	applied := make(map[model.PcdAppliedOp]bool, len(previous))
	for _, op := range previous {
		applied[op] = true
	}
	type key struct {
		kind merge.Aggregate
		name string
	}
	// origin maps a current name to the name it had before this pull.
	origin := map[key]string{}
	var order []key
	for _, r := range journal {
		table, ok := tableKinds[r.Table]
		content, own := files[r.File]
		if !ok || !own || applied[model.PcdAppliedOp{Path: r.File, SHA256: Hash(content)}] {
			continue
		}
		kind, oldName, newName := table.aggregate, r.OldName, r.NewName
		if table.preset != "" {
			oldName, newName = pcdcodec.PresetName(table.preset, oldName), pcdcodec.PresetName(table.preset, newName)
		}
		from := key{kind, oldName}
		start, chained := origin[from]
		if !chained {
			// Renaming a quality-definition set journals one row per
			// quality; only the first of them moves the name.
			if _, done := origin[key{kind, newName}]; done && kind == merge.AggregateQualitySize {
				continue
			}
			start = oldName
		}
		delete(origin, from)
		to := key{kind, newName}
		origin[to] = start
		order = append(order, to)
	}
	var out []model.PcdRename
	seen := map[key]bool{}
	for _, k := range order {
		start, ok := origin[k]
		if !ok || seen[k] || start == k.name {
			continue
		}
		seen[k] = true
		out = append(out, model.PcdRename{Kind: string(k.kind), OldName: start, NewName: k.name, Journal: true})
	}
	slices.SortFunc(out, func(a, b model.PcdRename) int {
		if a.Kind != b.Kind {
			return compare(a.Kind, b.Kind)
		}
		return compare(a.OldName, b.OldName)
	})
	return out
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
