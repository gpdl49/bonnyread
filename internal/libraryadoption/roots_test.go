//go:build !windows

package libraryadoption

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAdoptionRootOverlap(t *testing.T) {
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := func(name string) string { return filepath.Join(root, name) }
	for _, name := range []string{"downloads", "downloads/child", "existing", "existing/child", "writable"} {
		if err := os.Mkdir(path(name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(path("downloads"), path("downloads-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path("existing"), path("existing-link")); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name      string
		roots     []string
		protected string
	}{
		{"download descendant", []string{path("downloads/child")}, path("downloads")},
		{"download ancestor", []string{root}, path("downloads")},
		{"configured downloader symlink", []string{path("downloads/child")}, path("downloads-link")},
		{"adoption symlink", []string{path("existing-link")}, path("downloads")},
		{"adoption ancestor symlink", []string{path("existing-link/child")}, path("downloads")},
		{"nested adoption roots", []string{path("existing"), path("existing/child")}, path("downloads")},
		{"empty path entry", []string{path("existing"), ""}, path("downloads")},
		{"future writable path", []string{path("existing")}, path("existing/future/state")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Open(ctx, tc.roots, tc.protected); err == nil {
				t.Fatal("unsafe root configuration accepted")
			}
		})
	}
	lib, err := Open(ctx, []string{path("existing")}, path("writable"), path("state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := lib.CheckWrite(ctx, path("existing/child/backup.db")); err == nil {
		t.Fatal("allowed a backup inside a read-only root")
	}
	if err := lib.CheckWrite(ctx, path("writable/backup.db")); err != nil {
		t.Fatal(err)
	}
	if lib, err := Open(ctx, filepath.SplitList(""), path("downloads")); err != nil || len(lib.roots) != 0 {
		t.Fatalf("absent configuration enabled adoption: %v", err)
	}
}
