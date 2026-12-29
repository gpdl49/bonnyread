// Package pcdtest builds local PCD git repositories for tests: a schema
// repository holding the upstream schema 1.1.0 ops (MIT, see
// schema-1.1.0/LICENSE.txt) and synthetic databases on top of it.
package pcdtest

import (
	"embed"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
)

//go:embed schema-1.1.0
var schemaFS embed.FS

// Repo is a local repository written with go-git.
type Repo struct {
	t    testing.TB
	dir  string
	repo *git.Repository
}

// NewRepo initialises an empty repository in a temporary directory.
func NewRepo(t testing.TB) *Repo {
	t.Helper()
	dir := t.TempDir()
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	return &Repo{t: t, dir: dir, repo: repo}
}

// URL is the file:// URL of the repository.
func (r *Repo) URL() string { return "file://" + filepath.ToSlash(r.dir) }

// Commit replaces the tree with files, commits and moves branch to it.
func (r *Repo) Commit(branch string, files map[string]string) string {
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
		p := filepath.Join(r.dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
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

// Tag creates a lightweight tag.
func (r *Repo) Tag(name, commit string) {
	r.t.Helper()
	if _, err := r.repo.CreateTag(name, plumbing.NewHash(commit), nil); err != nil {
		r.t.Fatal(err)
	}
}

// SchemaFiles returns the upstream schema 1.1.0 tree.
func SchemaFiles() map[string]string {
	files := map[string]string{}
	_ = fs.WalkDir(schemaFS, "schema-1.1.0", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := schemaFS.ReadFile(p)
		files[path.Clean(p[len("schema-1.1.0/"):])] = string(b)
		return err
	})
	return files
}

// ExtensionFiles is a synthetic extension schema tree: additive bx_ tables
// shaped like the real ones, not a copy of the extension repository.
func ExtensionFiles() map[string]string {
	return map[string]string{
		"pcd.json": `{"name":"bonnyread-pcd","version":"0.1.0","license":"MIT"}`,
		"ops/0.schema.sql": `
CREATE TABLE bx_quality_profile_delay_profiles (
    quality_profile_name VARCHAR(100) PRIMARY KEY,
    delay_profile_name VARCHAR(100) NOT NULL,
    FOREIGN KEY (quality_profile_name) REFERENCES quality_profiles(name) ON DELETE CASCADE ON UPDATE CASCADE,
    FOREIGN KEY (delay_profile_name) REFERENCES delay_profiles(name) ON DELETE CASCADE ON UPDATE CASCADE
);
CREATE TABLE bx_delay_profile_tags (
    delay_profile_name VARCHAR(100) NOT NULL REFERENCES delay_profiles(name) ON DELETE CASCADE ON UPDATE CASCADE,
    tag_name VARCHAR(50) NOT NULL REFERENCES tags(name) ON DELETE CASCADE ON UPDATE CASCADE,
    PRIMARY KEY (delay_profile_name, tag_name)
);
CREATE TABLE bx_delay_profile_slots (
    delay_profile_name VARCHAR(100) NOT NULL REFERENCES delay_profiles(name) ON DELETE CASCADE ON UPDATE CASCADE,
    slot VARCHAR(50) NOT NULL,
    PRIMARY KEY (delay_profile_name, slot)
);
CREATE TABLE bx_delay_profile_seconds (
    delay_profile_name VARCHAR(100) PRIMARY KEY REFERENCES delay_profiles(name) ON DELETE CASCADE ON UPDATE CASCADE,
    usenet_delay_s INTEGER,
    torrent_delay_s INTEGER,
    ddl_delay_s INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE bx_condition_patterns (
    custom_format_name VARCHAR(100) NOT NULL,
    condition_name VARCHAR(100) NOT NULL,
    regular_expression_name VARCHAR(100) NOT NULL REFERENCES regular_expressions(name) ON UPDATE CASCADE,
    PRIMARY KEY (custom_format_name, condition_name),
    FOREIGN KEY (custom_format_name, condition_name) REFERENCES custom_format_conditions(custom_format_name, name) ON DELETE CASCADE ON UPDATE CASCADE
);
CREATE TABLE bx_condition_ranges (
    custom_format_name VARCHAR(100) NOT NULL,
    condition_name VARCHAR(100) NOT NULL,
    min_value INTEGER NULL,
    max_value INTEGER NULL,
    PRIMARY KEY (custom_format_name, condition_name),
    FOREIGN KEY (custom_format_name, condition_name) REFERENCES custom_format_conditions(custom_format_name, name) ON DELETE CASCADE ON UPDATE CASCADE
);
CREATE TABLE bx_condition_values (
    custom_format_name VARCHAR(100) NOT NULL,
    condition_name VARCHAR(100) NOT NULL,
    value VARCHAR(200) NOT NULL,
    PRIMARY KEY (custom_format_name, condition_name, value),
    FOREIGN KEY (custom_format_name, condition_name) REFERENCES custom_format_conditions(custom_format_name, name) ON DELETE CASCADE ON UPDATE CASCADE
);
CREATE TABLE bx_autograb_rules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name VARCHAR(100) UNIQUE NOT NULL,
    quality_profile_name VARCHAR(100) REFERENCES quality_profiles(name) ON UPDATE CASCADE,
    identity_policy VARCHAR(20) NOT NULL
);
`,
	}
}

// Extension serves ExtensionFiles at tag 0.1.0 and admits it as the
// extension schema repository.
func Extension(t testing.TB) *Repo {
	t.Helper()
	r := NewRepo(t)
	r.Tag("0.1.0", r.Commit("main", ExtensionFiles()))
	pcd.AllowExtensionRemoteForTests(r.URL())
	return r
}

// ManifestWithExtension is a pcd.json depending on schema and the
// extension schema.
func ManifestWithExtension(schema *Repo, spec string, extension *Repo, extensionSpec string) string {
	b, _ := json.Marshal(map[string]any{"name": "Synthetic", "version": "1.0.0", "license": "MIT",
		"dependencies": map[string]string{schema.URL(): spec, extension.URL(): extensionSpec}, "profilarr": map[string]string{"minimum_version": "2.0.0"}})
	return string(b)
}

// Schema serves the upstream schema at tag 1.1.0 and admits local remotes.
func Schema(t testing.TB) *Repo {
	t.Helper()
	r := NewRepo(t)
	r.Tag("1.1.0", r.Commit("main", SchemaFiles()))
	pcd.AllowLocalRemotesForTests(r.URL())
	return r
}

// Manifest is a pcd.json depending on schema at spec.
func Manifest(schema *Repo, spec string) string {
	b, _ := json.Marshal(map[string]any{"name": "Synthetic", "version": "1.0.0", "license": "MIT",
		"dependencies": map[string]string{schema.URL(): spec}, "profilarr": map[string]string{"minimum_version": "2.0.0"}})
	return string(b)
}
