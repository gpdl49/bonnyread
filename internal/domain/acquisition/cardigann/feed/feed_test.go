package feed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

type entry struct {
	name string
	mode int64
	kind byte
	data string
}

func archive(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header",
		PAXRecords: map[string]string{"comment": strings.Repeat("1", 40)}}); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: e.mode, Typeflag: e.kind, Size: int64(len(e.data))}
		if e.kind == tar.TypeSymlink {
			h.Linkname, h.Size = e.data, 0
		}
		if e.kind == tar.TypeDir {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tw.Write([]byte(e.data)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const top = "Indexers-1111111111111111111111111111111111111111/"

func standard(t *testing.T) []byte {
	return archive(t,
		entry{top, 0o775, tar.TypeDir, ""},
		entry{top + "README.md", 0o664, tar.TypeReg, "x"},
		entry{top + "definitions/", 0o775, tar.TypeDir, ""},
		entry{top + "definitions/v10/", 0o775, tar.TypeDir, ""},
		entry{top + "definitions/v10/old.yml", 0o664, tar.TypeReg, "old"},
		entry{top + "definitions/v11/", 0o775, tar.TypeDir, ""},
		entry{top + "definitions/v11/zeta.yml", 0o664, tar.TypeReg, "id: zeta\n"},
		entry{top + "definitions/v11/alpha.yml", 0o664, tar.TypeReg, "id: alpha\n"},
		entry{top + "definitions/v11/tool.sh", 0o775, tar.TypeReg, "#!/bin/sh\n"},
	)
}

// The expected IDs were computed with git: a flat directory holding these
// three files (tool.sh executable), then `git write-tree` on its index.
const standardTree = "e5348caa393756f8b7369cc0e7b219db74b38abd"

func TestExtractAndVerify(t *testing.T) {
	files, err := Extract(bytes.NewReader(standard(t)), "definitions/v11")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name)
	}
	if strings.Join(names, ",") != "alpha.yml,tool.sh,zeta.yml" || !files[1].Executable || files[0].Executable {
		t.Fatalf("files = %v", files)
	}
	if got := TreeID(files); got != standardTree {
		t.Fatalf("tree = %s", got)
	}
	if err := Verify(files, standardTree); err != nil {
		t.Fatal(err)
	}
	files[0].Data = []byte("id: changed\n")
	if err := Verify(files, standardTree); !errors.Is(err, ErrTree) {
		t.Fatalf("tampered verify = %v", err)
	}
	if err := Verify(files, "not-an-id"); !errors.Is(err, ErrTree) {
		t.Fatalf("bad id verify = %v", err)
	}
}

func TestExtractRejects(t *testing.T) {
	for name, data := range map[string][]byte{
		"symlink":  archive(t, entry{top + "d/a.yml", 0o777, tar.TypeSymlink, "/etc/passwd"}),
		"nested":   archive(t, entry{top + "d/sub/a.yml", 0o664, tar.TypeReg, "x"}),
		"two-tops": archive(t, entry{top + "d/a.yml", 0o664, tar.TypeReg, "x"}, entry{"other/d/b.yml", 0o664, tar.TypeReg, "x"}),
		"dotdot":   archive(t, entry{top + "x/../d/a.yml", 0o664, tar.TypeReg, "x"}),
		"too-big":  archive(t, entry{top + "d/a.yml", 0o664, tar.TypeReg, strings.Repeat("x", MaxFileBytes+1)}),
		"missing":  archive(t, entry{top + "e/a.yml", 0o664, tar.TypeReg, "x"}),
		"not-gzip": []byte("plain"),
	} {
		if _, err := Extract(bytes.NewReader(data), "d"); err == nil {
			t.Errorf("%s: extract succeeded", name)
		}
	}
}

func TestSourceValidate(t *testing.T) {
	good := Source{RepoURL: "https://github.com/Prowlarr/Indexers", Path: "definitions/v11",
		Commit: "223d3b12ee8504ae5175746c6a2ce95a475e5951", Tree: "5bf55e6be5285eddc48cfbaccc5ff4a5c0da8800"}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	u, err := good.ArchiveURL(DefaultOrigin)
	if err != nil || u.String() != "https://codeload.github.com/Prowlarr/Indexers/tar.gz/223d3b12ee8504ae5175746c6a2ce95a475e5951" {
		t.Fatalf("archive URL = %v, %v", u, err)
	}
	for _, bad := range []func(*Source){
		func(s *Source) { s.RepoURL = "https://example.com/a/b" },
		func(s *Source) { s.RepoURL = "http://github.com/a/b" },
		func(s *Source) { s.Path = "../x" },
		func(s *Source) { s.Path = "/abs" },
		func(s *Source) { s.Commit = "master" },
		func(s *Source) { s.Tree = strings.ToUpper(s.Tree) },
	} {
		s := good
		bad(&s)
		if s.Validate() == nil {
			t.Errorf("source %+v validated", s)
		}
	}
}

func TestFetch(t *testing.T) {
	body := standard(t)
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if strings.HasSuffix(r.URL.Path, "/2222222222222222222222222222222222222222") {
			http.NotFound(w, r)
			return
		}
		w.Write(body)
	}))
	defer srv.Close()
	client, err := httpx.New(httpx.Policy{Purpose: "definitions", Host: "test", Class: httpx.AdminConfigured, Timeout: 5e9})
	if err != nil {
		t.Fatal(err)
	}
	src := Source{RepoURL: "https://github.com/Prowlarr/Indexers", Path: "definitions/v11",
		Commit: "1111111111111111111111111111111111111111", Tree: standardTree}
	files, err := Fetch(context.Background(), client, srv.URL, src)
	if err != nil || len(files) != 3 {
		t.Fatalf("fetch = %d files, %v", len(files), err)
	}
	if paths[0] != "/Prowlarr/Indexers/tar.gz/1111111111111111111111111111111111111111" {
		t.Fatalf("path = %s", paths[0])
	}
	src.Tree = "5bf55e6be5285eddc48cfbaccc5ff4a5c0da8800"
	if _, err := Fetch(context.Background(), client, srv.URL, src); !errors.Is(err, ErrTree) {
		t.Fatalf("wrong tree fetch = %v", err)
	}
	src.Commit = "2222222222222222222222222222222222222222"
	if _, err := Fetch(context.Background(), client, srv.URL, src); err == nil {
		t.Fatal("404 fetch succeeded")
	}
}

func TestValidate(t *testing.T) {
	const base = "id: grebe\nname: Grebe\ntype: private\nlinks: [https://grebe.invalid/]\nlegacylinks: [https://old.invalid/]\ncaps: {}\nrequestDelay: 2.5\n"
	for _, tc := range []struct {
		name, body string
		errors     []string
		warnings   []string
	}{
		{"grebe.yml", base + "search:\n  paths: [{path: \"{{ .Keywords }}\"}]\n", nil, nil},
		{"other.yml", base + "search: {}\n", nil, []string{"id-mismatch"}},
		{"grebe.yml", base + "search:\n  paths: [{path: \"{{ if .Keywords }}\"}]\n", []string{"template"}, nil},
		{"grebe.yml", base + "search:\n  fields:\n    title:\n      filters: [{name: re_replace, args: [\"(\", \"\"]}]\n", []string{"regex"}, nil},
		{"grebe.yml", base + "search:\n  fields:\n    title:\n      filters: [{name: regexp, args: \"(a\"}]\n", []string{"regex"}, nil},
		{"grebe.yml", "id: grebe\nname: x\n", []string{"missing-links", "missing-caps", "missing-search"}, nil},
		{"grebe.yml", "id: grebe\n---\nid: x\n", []string{"yaml"}, nil},
		{"grebe.yml", "- a\n", []string{"document"}, nil},
		{"grebe.yml", "id: grebe\nlinks: [a]\nname: \"N\\/A\"\ncaps: {}\nsearch: {}\n", nil, nil},
		{"grebe.yml", "id: grebe\nlinks: [a]\nname: n\ncaps: {}\nsearch: {}\nrequestDelay: -1\n", []string{"request-delay"}, nil},
	} {
		r := Validate(tc.name, []byte(tc.body))
		if strings.Join(r.Errors, ",") != strings.Join(tc.errors, ",") || strings.Join(r.Warnings, ",") != strings.Join(tc.warnings, ",") ||
			r.Valid != (len(tc.errors) == 0) {
			t.Errorf("%q: result %+v; want errors %v warnings %v", tc.body, r, tc.errors, tc.warnings)
		}
	}
	r := Validate("grebe.yml", []byte(base+"search: {}\n"))
	if r.Meta.Name != "Grebe" || r.Meta.Type != "private" || r.Meta.RequestDelay != 2.5 ||
		r.Meta.Links[0] != "https://grebe.invalid/" || r.Meta.LegacyLinks[0] != "https://old.invalid/" {
		t.Fatalf("meta = %+v", r.Meta)
	}
}

// TestExtractNested covers the autobrr feed layout, whose tombstones live in
// a deprecated/ subdirectory. The expected tree ID was computed by Git for
// the same files; "deprecated-notes" checks Git's directory ordering.
func TestExtractNested(t *testing.T) {
	const root = "autobrr-1111111111111111111111111111111111111111/"
	data := archive(t,
		entry{name: root, kind: tar.TypeDir},
		entry{name: root + "d/", kind: tar.TypeDir},
		entry{name: root + "d/a.yaml", mode: 0o644, kind: tar.TypeReg, data: "a: 1\n"},
		entry{name: root + "d/deprecated-notes", mode: 0o644, kind: tar.TypeReg, data: "x\n"},
		entry{name: root + "d/deprecated/", kind: tar.TypeDir},
		entry{name: root + "d/deprecated/old.yaml", mode: 0o644, kind: tar.TypeReg, data: "old: 3\n"},
		entry{name: root + "d/z.yaml", mode: 0o644, kind: tar.TypeReg, data: "z: 2\n"},
	)
	if _, err := Extract(bytes.NewReader(data), "d"); !errors.Is(err, ErrArchive) {
		t.Fatalf("flat Extract accepted a subdirectory: %v", err)
	}
	files, err := ExtractNested(bytes.NewReader(data), "d")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name)
	}
	if strings.Join(names, ",") != "a.yaml,deprecated-notes,deprecated/old.yaml,z.yaml" {
		t.Fatalf("names %v", names)
	}
	if err := Verify(files, "7e8061aa2ef65accae1e666a891c3936b905fbd8"); err != nil {
		t.Fatalf("tree %s: %v", TreeID(files), err)
	}
	deeper := archive(t, entry{name: root + "d/deprecated/deeper/x.yaml", mode: 0o644, kind: tar.TypeReg, data: "x"})
	if _, err := ExtractNested(bytes.NewReader(deeper), "d"); !errors.Is(err, ErrArchive) {
		t.Fatalf("accepted two levels: %v", err)
	}
}

// The global header of a commit tarball names its commit.
func TestFetchRejectsAnotherCommitsArchive(t *testing.T) {
	body := standard(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(body) }))
	defer srv.Close()
	client, err := httpx.New(httpx.Policy{Purpose: "definitions", Host: "test", Class: httpx.AdminConfigured, Timeout: 5e9})
	if err != nil {
		t.Fatal(err)
	}
	src := Source{RepoURL: "https://github.com/Prowlarr/Indexers", Path: "definitions/v11",
		Commit: strings.Repeat("3", 40), Tree: standardTree}
	if _, err := Fetch(context.Background(), client, srv.URL, src); !errors.Is(err, ErrCommit) {
		t.Fatalf("fetch = %v", err)
	}
}

func TestResolveRefAndPathTree(t *testing.T) {
	commit, root, mid, leaf := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/Prowlarr/Indexers/commits":
			if r.URL.Query().Get("sha") != "master" || r.URL.Query().Get("per_page") != "1" {
				http.Error(w, "rate limited", http.StatusForbidden)
				return
			}
			w.Write([]byte(`[{"sha":"` + commit + `","commit":{"tree":{"sha":"` + root + `"}}}]`))
		case "/repos/Prowlarr/Indexers/git/trees/" + root:
			w.Write([]byte(`{"tree":[{"path":"definitions","type":"tree","sha":"` + mid + `"},{"path":"v11","type":"blob","sha":"` + root + `"}]}`))
		case "/repos/Prowlarr/Indexers/git/trees/" + mid:
			w.Write([]byte(`{"tree":[{"path":"v11","type":"tree","sha":"` + leaf + `"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client, err := httpx.New(httpx.Policy{Purpose: "definitions", Host: "test", Class: httpx.AdminConfigured, Timeout: 5e9})
	if err != nil {
		t.Fatal(err)
	}
	ctx, repo := t.Context(), "https://github.com/Prowlarr/Indexers"
	head, err := ResolveRef(ctx, client, srv.URL, repo, "master")
	if err != nil || head.Commit != commit || head.RootTree != root {
		t.Fatalf("head = %+v, %v", head, err)
	}
	tree, err := PathTree(ctx, client, srv.URL, repo, root, "definitions/v11")
	if err != nil || tree != leaf {
		t.Fatalf("tree = %s, %v", tree, err)
	}
	if _, err := PathTree(ctx, client, srv.URL, repo, root, "definitions/v12"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing path = %v", err)
	}
	if _, err := ResolveRef(ctx, client, srv.URL, repo, "develop"); !errors.Is(err, ErrRef) {
		t.Fatalf("API error = %v", err)
	}
	if _, err := ResolveRef(ctx, client, srv.URL, repo, "../x"); !errors.Is(err, ErrSource) {
		t.Fatalf("bad ref = %v", err)
	}
}
