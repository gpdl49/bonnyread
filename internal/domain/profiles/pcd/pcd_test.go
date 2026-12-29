package pcd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func init() { allowFileRemotes = true }

// testRepo is a local git repository written with go-git.
type testRepo struct {
	t    *testing.T
	dir  string
	repo *git.Repository
}

func newRepo(t *testing.T) *testRepo {
	t.Helper()
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	return &testRepo{t: t, dir: dir, repo: repo}
}

func (r *testRepo) url() string { return "file://" + filepath.ToSlash(r.dir) }

// commit replaces the worktree with files and commits on branch.
func (r *testRepo) commit(branch string, files map[string]string) string {
	r.t.Helper()
	wt, err := r.repo.Worktree()
	if err != nil {
		r.t.Fatal(err)
	}
	entries, _ := os.ReadDir(r.dir)
	for _, e := range entries {
		if e.Name() != ".git" {
			os.RemoveAll(filepath.Join(r.dir, e.Name()))
		}
	}
	for name, content := range files {
		path := filepath.Join(r.dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		r.t.Fatal(err)
	}
	hash, err := wt.Commit("synthetic", &git.CommitOptions{All: true, AllowEmptyCommits: true,
		Author: &object.Signature{Name: "t", Email: "t@example.test", When: time.Unix(1700000000, 0)}})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName(branch), hash)); err != nil {
		r.t.Fatal(err)
	}
	return hash.String()
}

func (r *testRepo) tag(name, commit string) {
	r.t.Helper()
	if _, err := r.repo.CreateTag(name, plumbing.NewHash(commit), nil); err != nil {
		r.t.Fatal(err)
	}
}

// schemaRepo serves the upstream schema 1.1.0 ops from testdata, tagged.
func schemaRepo(t *testing.T) *testRepo {
	t.Helper()
	files := map[string]string{}
	root := filepath.Join("pcdtest", "schema-1.1.0")
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		b, err := os.ReadFile(p)
		files[filepath.ToSlash(rel)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	r := newRepo(t)
	r.tag("1.0.0", r.commit("main", map[string]string{"pcd.json": "{}"}))
	r.tag("1.1.0", r.commit("main", files))
	schemaURLAliases[CanonicalRepoURL(r.url())] = true
	return r
}

func manifestFor(schema *testRepo, spec string) string {
	b, _ := json.Marshal(map[string]any{"name": "Synthetic", "version": "1.0.0",
		"dependencies": map[string]string{schema.url(): spec}, "profilarr": map[string]string{"minimum_version": "2.0.0"}})
	return string(b)
}

const baseOps = `
INSERT INTO tags (name) VALUES ('Streaming');
INSERT INTO regular_expressions (name, pattern) VALUES ('x265', '\b(x265|HEVC)\b'), ('Broken', '(unclosed');
INSERT INTO regular_expression_tags VALUES ('x265', 'Streaming');
INSERT INTO custom_formats (name, description, include_in_rename) VALUES ('x265 (HD)', 'HEVC in HD', 0);
INSERT INTO custom_format_conditions (custom_format_name, name, type, arr_type, negate, required)
  VALUES ('x265 (HD)', 'x265', 'release_title', 'all', 0, 1),
         ('x265 (HD)', 'Not 2160p', 'resolution', 'radarr', 1, 1),
         ('x265 (HD)', 'French', 'language', 'sonarr', 0, 0);
INSERT INTO condition_patterns VALUES ('x265 (HD)', 'x265', 'x265');
INSERT INTO condition_resolutions VALUES ('x265 (HD)', 'Not 2160p', '2160p');
INSERT INTO condition_languages VALUES ('x265 (HD)', 'French', 'French', 0);
INSERT INTO custom_format_tests (custom_format_name, title, type, should_match) VALUES ('x265 (HD)', 'Movie.2020.1080p.x265-GRP', 'movie', 1);
INSERT INTO quality_profiles (name, upgrades_allowed, minimum_custom_format_score, upgrade_until_score, upgrade_score_increment)
  VALUES ('1080p', 1, 0, 1000, 10);
INSERT INTO quality_groups (quality_profile_name, name) VALUES ('1080p', 'WEB 1080p');
INSERT INTO quality_group_members (quality_profile_name, quality_group_name, quality_name, position)
  VALUES ('1080p', 'WEB 1080p', 'WEBRip-1080p', 1), ('1080p', 'WEB 1080p', 'WEBDL-1080p', 0);
INSERT INTO quality_profile_qualities (quality_profile_name, quality_group_name, position, enabled, upgrade_until)
  VALUES ('1080p', 'WEB 1080p', 0, 1, 1);
INSERT INTO quality_profile_qualities (quality_profile_name, quality_name, position, enabled, upgrade_until)
  VALUES ('1080p', 'Bluray-1080p', 1, 1, 0);
INSERT INTO quality_profile_languages VALUES ('1080p', 'Original', 'must');
INSERT INTO quality_profile_custom_formats VALUES ('1080p', 'x265 (HD)', 'all', -1000), ('1080p', 'x265 (HD)', 'sonarr', 50);
INSERT INTO delay_profiles (name, preferred_protocol, usenet_delay, torrent_delay) VALUES ('Default', 'prefer_usenet', 0, 60);
INSERT INTO quality_profile_tags VALUES ('1080p', 'Streaming');
-- The helper functions resolve ids by name (PRF-020).
UPDATE quality_profiles SET description = 'id ' || qp('1080p') WHERE id = qp('1080p');
`

func TestPrepareDecodesAndTracksRenames(t *testing.T) {
	ctx := context.Background()
	schema := schemaRepo(t)
	db := newRepo(t)
	c1 := db.commit("v2", map[string]string{"pcd.json": manifestFor(schema, "^1.0"), "ops/0.base.sql": baseOps, "README.md": "synthetic"})

	p, err := Prepare(ctx, Remote{URL: db.url()}, Target{Branch: "v2"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Commit != c1 || p.Dependency.Tag != "1.1.0" || len(p.AppliedOps) != 1 || len(p.Renames) != 0 {
		t.Fatalf("prepared = %+v", p)
	}
	docs := map[Key]Doc{}
	for _, d := range p.Docs {
		docs[Key{d.Kind, d.Name}] = d
	}
	ids := map[Key]int64{}
	next := int64(1)
	for k := range docs {
		ids[k] = next
		next++
	}
	resolve := func(kind merge.Aggregate, name string) (int64, bool) {
		id, ok := ids[Key{kind, name}]
		return id, ok
	}
	encode := func(kind merge.Aggregate, name string) (map[string]string, []model.PcdProblem) {
		t.Helper()
		d, ok := docs[Key{kind, name}]
		if !ok {
			t.Fatalf("no %s %q in %v", kind, name, slices.Collect(func(yield func(Key) bool) {
				for k := range docs {
					yield(k)
				}
			}))
		}
		doc, problems, err := d.Encode(resolve)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for k, v := range doc {
			out[k] = v.String()
		}
		return out, problems
	}
	cf, problems := encode(merge.AggregateCustomFormat, "x265 (HD)")
	regexID := ids[Key{merge.AggregateRegex, "x265"}]
	want := map[string]string{
		"name": `"x265 (HD)"`, "description": `"HEVC in HD"`, "include_in_rename": "false",
		"conditions[x265]":                       `{"domain":"*","negate":false,"regex":` + itoa(regexID) + `,"required":true,"type":"release_title"}`,
		"conditions[Not 2160p]":                  `{"domain":"movie","negate":true,"required":true,"type":"resolution","value":"2160p"}`,
		"conditions[French]":                     `{"domain":"tv","except":false,"negate":false,"required":false,"type":"language","value":"fr"}`,
		"tests[Movie.2020.1080p.x265-GRP|movie]": `{"should_match":true}`,
	}
	if !mapsEqual(cf, want) || len(problems) != 0 {
		t.Fatalf("custom format = %v, problems %v", cf, problems)
	}
	profile, problems := encode(merge.AggregateQualityProfile, "1080p")
	cfID := itoa(ids[Key{merge.AggregateCustomFormat, "x265 (HD)"}])
	if profile["items"] != `[{"cutoff":true,"enabled":true,"group":{"members":["WEBDL-1080p","WEBRip-1080p"],"name":"WEB 1080p"}},{"cutoff":false,"enabled":true,"quality":"Bluray-1080p"}]` ||
		profile["language"] != `"original"` || profile["scores["+cfID+"][*]"] != "-1000" || profile["scores["+cfID+"][tv]"] != "50" ||
		profile["tags[Streaming]"] != "true" || profile["upgrade_score_increment"] != "10" || !strings.HasPrefix(profile["description"], `"id `) || len(problems) != 0 {
		t.Fatalf("profile = %v, problems %v", profile, problems)
	}
	delay, _ := encode(merge.AggregateDelayProfile, "Default")
	if delay["protocol"] != `{"preferred_protocol":"prefer_usenet"}` || delay["torrent_delay"] != "60" ||
		delay["bypass"] != `{"bypass_if_above_custom_format_score":false,"bypass_if_highest_quality":false}` {
		t.Fatalf("delay = %v", delay)
	}
	broken := docs[Key{merge.AggregateRegex, "Broken"}]
	if len(broken.Problems) != 1 || broken.Problems[0].Code != "pattern_compile" {
		t.Fatalf("broken regex problems = %v", broken.Problems)
	}

	// Commit 2 renames the CF twice (chain) and the regex once; the first
	// op file is unchanged, so its journal entries are not this pull's.
	renameOps := `UPDATE custom_formats SET name = 'x265 (FHD)' WHERE name = 'x265 (HD)';
UPDATE custom_formats SET name = 'x265 (1080p)' WHERE name = 'x265 (FHD)';
UPDATE regular_expressions SET name = 'HEVC' WHERE name = 'x265';`
	c2 := db.commit("v2", map[string]string{"pcd.json": manifestFor(schema, "1.1.0"), "ops/0.base.sql": baseOps, "ops/1.rename.sql": renameOps})
	p2, err := Prepare(ctx, Remote{URL: db.url()}, Target{Commit: c2}, nil, p.AppliedOps)
	if err != nil {
		t.Fatal(err)
	}
	wantRenames := []model.PcdRename{
		{Kind: "custom_format", OldName: "x265 (HD)", NewName: "x265 (1080p)", Journal: true},
		{Kind: "regex", OldName: "x265", NewName: "HEVC", Journal: true},
	}
	if !slices.Equal(p2.Renames, wantRenames) {
		t.Fatalf("renames = %+v", p2.Renames)
	}
	// Replayed from nothing (previous nil), the rename file is new too, but
	// pinning back to c1 has no renames.
	back, err := Prepare(ctx, Remote{URL: db.url()}, Target{Commit: c1}, nil, p2.AppliedOps)
	if err != nil || len(back.Renames) != 0 || back.Commit != c1 {
		t.Fatalf("rollback = %+v, %v", back, err)
	}
}

func TestPrepareBlocksAndFails(t *testing.T) {
	ctx := context.Background()
	schema := schemaRepo(t)
	db := newRepo(t)
	cases := []struct {
		name    string
		files   map[string]string
		blocked bool
		file    string
	}{
		{"failing op", map[string]string{"pcd.json": manifestFor(schema, "1.1.0"), "ops/0.base.sql": baseOps, "ops/1.bad.sql": "INSERT INTO nope VALUES (1);"}, true, "ops/1.bad.sql"},
		{"failing tweak", map[string]string{"pcd.json": manifestFor(schema, "1.1.0"), "ops/0.base.sql": baseOps, "tweaks/a.sql": "UPDATE x SET y = 1;"}, true, "tweaks/a.sql"},
		{"schema major", map[string]string{"pcd.json": manifestFor(schema, "2.0.0")}, true, ""},
		{"profilarr level", map[string]string{"pcd.json": strings.Replace(manifestFor(schema, "1.1.0"), `"2.0.0"`, `"3.0.0"`, 1)}, true, ""},
		{"no manifest", map[string]string{"ops/0.base.sql": baseOps}, true, ""},
		{"missing tag", map[string]string{"pcd.json": manifestFor(schema, "1.9.0")}, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			commit := db.commit("main", c.files)
			_, err := Prepare(ctx, Remote{URL: db.url()}, Target{Commit: commit}, nil, nil)
			var prep *PrepareError
			if !errors.As(err, &prep) || prep.Blocked != c.blocked || prep.File != c.file {
				t.Fatalf("err = %#v", err)
			}
		})
	}
	if _, err := Prepare(ctx, Remote{URL: db.url()}, Target{Branch: "nope"}, nil, nil); !errors.Is(err, ErrRefNotFound) {
		t.Fatalf("missing branch = %v", err)
	}
	if _, err := Prepare(ctx, Remote{URL: db.url()}, Target{Commit: strings.Repeat("a", 40)}, nil, nil); !errors.Is(err, ErrRefNotFound) {
		t.Fatalf("missing commit = %v", err)
	}
}

func TestCheckRemoteURL(t *testing.T) {
	allowFileRemotes = false
	defer func() { allowFileRemotes = true }()
	for raw, ok := range map[string]bool{
		"https://github.com/Dictionarry-Hub/database": true,
		"http://github.com/x/y":                       false,
		"https://user:pw@github.com/x/y":              false,
		"file:///tmp/x":                               false,
		"https://github.com/x/y?x=1":                  false,
		"git@github.com:x/y.git":                      false,
	} {
		if err := CheckRemoteURL(raw); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestOrderedOps(t *testing.T) {
	files := map[string][]byte{"ops/10.b.sql": nil, "ops/2.a.sql": nil, "ops/zeta.sql": nil, "ops/alpha.sql": nil,
		"ops/0.x.sql": nil, "ops/readme.md": nil, "tweaks/1.t.sql": nil}
	got := OrderedOps(files, "ops")
	want := []string{"ops/0.x.sql", "ops/2.a.sql", "ops/10.b.sql", "ops/alpha.sql", "ops/zeta.sql"}
	if !slices.Equal(got, want) {
		t.Fatalf("order = %v", got)
	}
}

func TestResolveTag(t *testing.T) {
	refs := map[string]string{"refs/tags/1.0.0": "a", "refs/tags/1.1.0": "b", "refs/tags/1.2.3": "c", "refs/tags/2.0.0": "d", "refs/tags/v1.3.0": "e", "refs/heads/1.9.0": "f"}
	for spec, want := range map[string]string{"^1.1": "v1.3.0", "1.1.0": "1.1.0", "^2.0.0": "2.0.0", "^1.0.0": "v1.3.0"} {
		tag, _, err := ResolveTag(spec, refs)
		if err != nil || tag != want {
			t.Errorf("%s: %s %v", spec, tag, err)
		}
	}
	if _, _, err := ResolveTag("1.9.0", refs); !errors.Is(err, ErrRefNotFound) {
		t.Fatalf("branch is not a tag: %v", err)
	}
}

func TestReplayRequiresNoNetworkAndReleases(t *testing.T) {
	ctx := context.Background()
	s, err := Replay(ctx, []OpFile{{Path: "a.sql", Content: []byte("CREATE TABLE quality_profiles (id INTEGER PRIMARY KEY, name TEXT UNIQUE); INSERT INTO quality_profiles (name) VALUES ('P'); CREATE TABLE extra (x);")}},
		[]OpFile{{Path: "ops/1.sql", Own: true, Content: []byte("UPDATE quality_profiles SET name = 'Q' WHERE id = qp('P');")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Renames) != 1 || s.Renames[0] != (Rename{Table: "quality_profiles", OldName: "P", NewName: "Q", File: "ops/1.sql"}) || !slices.Contains(s.Unknown, "extra") {
		t.Fatalf("renames %v unknown %v", s.Renames, s.Unknown)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// The lock is released: a second replay runs.
	_, err = Replay(ctx, []OpFile{{Path: "b.sql", Content: []byte("SELECT qp('missing');")}})
	var replayErr *ReplayError
	if !errors.As(err, &replayErr) || replayErr.File != "b.sql" || !errors.Is(err, ErrReplay) {
		t.Fatalf("helper error = %v", err)
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// TestManifestExtensionDependency: the extension schema is the only
// dependency admitted besides the upstream schema (PRF-067), and a 0.x
// caret range admits only patch releases.
func TestManifestExtensionDependency(t *testing.T) {
	m := Manifest{Name: "x", Dependencies: map[string]string{UpstreamSchemaURL: "1.1.0", "https://github.com/gpdl49/bonnyread-pcd.git": "^0.1.0"}}
	dep, ext, err := m.Check()
	if err != nil || dep.URL != UpstreamSchemaURL || ext == nil || ext.URL != ExtensionSchemaURL || ext.Spec != "^0.1.0" {
		t.Fatalf("check = %+v %+v %v", dep, ext, err)
	}
	m.Dependencies = map[string]string{UpstreamSchemaURL: "1.1.0"}
	if _, ext, err := m.Check(); err != nil || ext != nil {
		t.Fatalf("no extension = %+v %v", ext, err)
	}
	for name, deps := range map[string]map[string]string{
		"extension major": {UpstreamSchemaURL: "1.1.0", ExtensionSchemaURL: "1.0.0"},
		"other":           {UpstreamSchemaURL: "1.1.0", "https://example.test/other": "1.0.0"},
		"extension only":  {ExtensionSchemaURL: "0.1.0"},
	} {
		m.Dependencies = deps
		if _, _, err := m.Check(); !errors.Is(err, ErrIncompatible) {
			t.Errorf("%s: %v", name, err)
		}
	}
	refs := map[string]string{"refs/tags/0.1.0": "a", "refs/tags/0.1.3": "b", "refs/tags/0.2.0": "c"}
	if tag, _, err := ResolveTag("^0.1.0", refs); err != nil || tag != "0.1.3" {
		t.Fatalf("^0.1.0 = %s %v", tag, err)
	}
}

// TestPrepareAppliesExtensionSchema: the extension schema's ops replay
// after the upstream schema, so a database's ops may write bx_ tables.
func TestPrepareAppliesExtensionSchema(t *testing.T) {
	ctx := context.Background()
	schema := schemaRepo(t)
	ext := newRepo(t)
	files := map[string]string{"pcd.json": `{"name":"bonnyread-pcd","version":"0.1.0"}`, "ops/0.schema.sql": `
CREATE TABLE bx_quality_profile_delay_profiles (quality_profile_name VARCHAR(100) PRIMARY KEY REFERENCES quality_profiles(name) ON UPDATE CASCADE,
    delay_profile_name VARCHAR(100) NOT NULL REFERENCES delay_profiles(name) ON UPDATE CASCADE);
CREATE TABLE bx_autograb_rules (id INTEGER PRIMARY KEY AUTOINCREMENT, name VARCHAR(100) UNIQUE NOT NULL,
    quality_profile_name VARCHAR(100) REFERENCES quality_profiles(name) ON UPDATE CASCADE, identity_policy VARCHAR(20) NOT NULL, upgrade_policy VARCHAR(30));
`}
	ext.tag("0.1.0", ext.commit("main", files))
	extensionURLAliases[CanonicalRepoURL(ext.url())] = true
	manifest, _ := json.Marshal(map[string]any{"name": "Synthetic", "version": "1.0.0",
		"dependencies": map[string]string{schema.url(): "1.1.0", ext.url(): "^0.1.0"}})
	db := newRepo(t)
	commit := db.commit("main", map[string]string{"pcd.json": string(manifest), "ops/0.base.sql": baseOps + `
INSERT INTO bx_quality_profile_delay_profiles VALUES ('1080p', 'Default');
INSERT INTO bx_autograb_rules (name, quality_profile_name, identity_policy, upgrade_policy) VALUES ('Racing', '1080p', 'episode', 'profile_upgrade');
`})
	p, err := Prepare(ctx, Remote{URL: db.url()}, Target{Commit: commit}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Extension == nil || p.Extension.Tag != "0.1.0" || p.Extension.URL != ExtensionSchemaURL || len(p.ExtensionFiles) == 0 {
		t.Fatalf("extension = %+v", p.Extension)
	}
	// Without the extension dependency the same ops fail.
	plain := db.commit("main", map[string]string{"pcd.json": manifestFor(schema, "1.1.0"), "ops/0.base.sql": baseOps + `
INSERT INTO bx_quality_profile_delay_profiles VALUES ('1080p', 'Default');
`})
	var prep *PrepareError
	if _, err := Prepare(ctx, Remote{URL: db.url()}, Target{Commit: plain}, nil, nil); !errors.As(err, &prep) || !prep.Blocked {
		t.Fatalf("bx_ op without the extension = %v", err)
	}
}
