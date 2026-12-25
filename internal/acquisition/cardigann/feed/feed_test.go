package feed

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

const testCommit = "0123456789abcdef0123456789abcdef01234567"

type entry struct {
	name string
	body string
	mode int64
	kind byte
}

func archive(t *testing.T, comment string, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if comment != "" {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header",
			PAXRecords: map[string]string{"comment": comment}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: e.mode, Typeflag: e.kind, Size: int64(len(e.body))}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if h.Typeflag != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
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

var feedEntries = []entry{
	{name: "Indexers-x/", kind: tar.TypeDir},
	{name: "Indexers-x/README.md", body: "readme"},
	{name: "Indexers-x/definitions/", kind: tar.TypeDir},
	{name: "Indexers-x/definitions/v10/old.yml", body: "id: old\n"},
	{name: "Indexers-x/definitions/v11/", kind: tar.TypeDir},
	{name: "Indexers-x/definitions/v11/b.yml", body: "id: b\nname: B\n"},
	{name: "Indexers-x/definitions/v11/a.yml", body: "id: a\nname: A\n"},
	{name: "Indexers-x/definitions/v11/run.sh", body: "#!/bin/sh\n", mode: 0o755},
}

func TestExtractAndTreeID(t *testing.T) {
	files, err := Extract(bytes.NewReader(archive(t, testCommit, feedEntries...)), testCommit, "definitions/v11")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name)
	}
	if strings.Join(names, ",") != "a.yml,b.yml,run.sh" || !files[2].Executable || files[0].Executable {
		t.Fatalf("files = %v", files)
	}
	// Mode is part of the tree: flipping the executable bit changes the ID.
	before := TreeID(files)
	files[2].Executable = false
	if TreeID(files) == before {
		t.Fatal("executable bit did not change the tree ID")
	}
}

func TestTreeIDMatchesGit(t *testing.T) {
	// `git write-tree` over a.txt ("hello\n", 100644) and b.sh ("x\n", 100755).
	files := []File{{Name: "a.txt", Data: []byte("hello\n")}, {Name: "b.sh", Data: []byte("x\n"), Executable: true}}
	if got, want := TreeID(files), "8aaf5c6b27ae8bcbe6f39ba2bd1b90c42400964b"; got != want {
		t.Fatalf("tree = %s, want %s", got, want)
	}
}

func TestExtractRejects(t *testing.T) {
	for name, entries := range map[string][]entry{
		"subdirectory": append(feedEntries[:5:5], entry{name: "Indexers-x/definitions/v11/sub/c.yml", body: "x"}),
		"symlink":      append(feedEntries[:5:5], entry{name: "Indexers-x/definitions/v11/l.yml", kind: tar.TypeSymlink}),
		"second root":  append(feedEntries[:5:5], entry{name: "Other/definitions/v11/c.yml", body: "x"}),
		"oversize":     append(feedEntries[:5:5], entry{name: "Indexers-x/definitions/v11/big.yml", body: strings.Repeat("x", MaxFileBytes+1)}),
	} {
		if _, err := Extract(bytes.NewReader(archive(t, testCommit, entries...)), testCommit, "definitions/v11"); !errors.Is(err, ErrArchive) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if _, err := Extract(bytes.NewReader(archive(t, strings.Repeat("f", 40), feedEntries...)), testCommit, "definitions/v11"); !errors.Is(err, ErrCommit) {
		t.Errorf("commit comment: err = %v", err)
	}
	if _, err := Extract(bytes.NewReader(archive(t, testCommit, feedEntries...)), testCommit, "definitions/v12"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing path: err = %v", err)
	}
	if _, err := Extract(strings.NewReader("not gzip"), testCommit, "definitions/v11"); !errors.Is(err, ErrArchive) {
		t.Errorf("garbage: err = %v", err)
	}
}

func TestFetch(t *testing.T) {
	body := archive(t, testCommit, feedEntries...)
	files, err := Extract(bytes.NewReader(body), testCommit, "definitions/v11")
	if err != nil {
		t.Fatal(err)
	}
	tree := TreeID(files)
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path != "/Prowlarr/Indexers/tar.gz/"+testCommit {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	defer server.Close()
	client, err := NewClient(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	source := Source{Repository: DefaultRepository, Path: DefaultPath, ArchiveBase: server.URL}
	got, err := Fetch(context.Background(), client, source, Pin{Commit: testCommit, Tree: tree})
	if err != nil || len(got) != 3 {
		t.Fatalf("Fetch = %d files, %v", len(got), err)
	}
	if _, err := Fetch(context.Background(), client, source, Pin{Commit: testCommit, Tree: strings.Repeat("0", 40)}); !errors.Is(err, ErrTree) {
		t.Errorf("tree mismatch: err = %v", err)
	}
	if _, err := Fetch(context.Background(), client, source, Pin{Commit: strings.Repeat("1", 40), Tree: tree}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown commit: err = %v", err)
	}
	if _, err := Fetch(context.Background(), client, source, Pin{Commit: "HEAD", Tree: tree}); !errors.Is(err, ErrPin) {
		t.Errorf("short pin: err = %v", err)
	}
	for _, repo := range []string{"http://github.com/a/b", "https://example.com/a/b", "https://github.com/a", "https://github.com/a/b/c", "https://github.com/../b"} {
		if _, err := (Source{Repository: repo}).ArchiveURL(testCommit); err == nil {
			t.Errorf("%s: accepted", repo)
		}
	}
}

// TestPinnedArchive checks the real pinned feed when a downloaded tarball is
// supplied: BONNYREAD_CARDIGANN_ARCHIVE=/path/to/Indexers-<commit>.tar.gz.
// The archive is never committed (ACQ-036).
func TestPinnedArchive(t *testing.T) {
	path := os.Getenv("BONNYREAD_CARDIGANN_ARCHIVE")
	if path == "" {
		t.Skip("BONNYREAD_CARDIGANN_ARCHIVE not set")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	files, err := Extract(f, DefaultCommit, DefaultPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := TreeID(files); got != DefaultTree {
		t.Fatalf("tree = %s, want %s", got, DefaultTree)
	}
	defs := Definitions(files, DefaultSchemaVersion)
	byCode := map[string]int{}
	valid := 0
	for _, d := range defs {
		if d.Valid {
			valid++
		}
		for _, issue := range d.Issues {
			byCode[issue.Code]++
		}
	}
	t.Logf("%d files, %d definitions, %d valid, issues %v", len(files), len(defs), valid, byCode)
}
