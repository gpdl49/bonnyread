package placement

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func markedLibrary(t *testing.T) (string, uuid.UUID) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.MustParse(marker)
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := CreateMarker(root, id); err != nil {
		t.Fatal(err)
	}
	return base, id
}

// Retire, Unretire and DeleteRetired are idempotent, so a replay of any
// journal step is safe (IMP-044, IMP-047).
func TestRetireStepsReplay(t *testing.T) {
	library, id := markedLibrary(t)
	rel := filepath.Join("Movie (2024)", "Movie (2024).mkv")
	createDirectory(t, filepath.Join(library, "Movie (2024)"))
	writeFile(t, filepath.Join(library, rel), "old")
	retired := filepath.Join(library, RetiredName(rel, "op-1"))
	if filepath.Base(retired) != ".Movie (2024).mkv.br-op-1.retired" {
		t.Fatalf("retired name = %q", retired)
	}
	for range 2 {
		if err := Retire(library, id, rel, "op-1"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(library, rel)); !os.IsNotExist(err) {
		t.Fatalf("original after Retire: %v", err)
	}
	for range 2 {
		if err := Unretire(library, id, rel, "op-1"); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(library, rel)); err != nil || string(got) != "old" {
		t.Fatalf("restored = %q, %v", got, err)
	}
	if err := Retire(library, id, rel, "op-1"); err != nil {
		t.Fatal(err)
	}
	// A new file at the original name keeps the retired copy on Unretire.
	writeFile(t, filepath.Join(library, rel), "new")
	if err := Unretire(library, id, rel, "op-1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(library, rel)); string(got) != "new" {
		t.Fatalf("Unretire replaced the new file: %q", got)
	}
	// Retiring again refuses a taken retired name rather than overwrite it.
	if err := Retire(library, id, rel, "op-1"); err == nil {
		t.Fatal("Retire overwrote a retired file")
	}
	for range 2 {
		if err := DeleteRetired(library, id, rel, "op-1"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(retired); !os.IsNotExist(err) {
		t.Fatalf("retired file after Clean: %v", err)
	}
	if err := Retire(library, id, filepath.Join("Gone", "x.mkv"), "op-1"); err == nil {
		t.Fatal("Retire of a missing file succeeded")
	}
	if err := Retire(library, uuid.New(), rel, "op-2"); err == nil {
		t.Fatal("Retire ignored the root marker")
	}
}
