package roots

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

func TestLibraryRootMarkerHealth(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	want := uuid.New()
	if err := db.Catalog.RootFolder.Create().SetID("movies").SetPath(dir).
		SetMediaKind(rootfolder.MediaKindMovie).SetMarker(want).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	check := HealthCheck{Catalog: db.Catalog}
	requireReason := func(reason string) {
		t.Helper()
		issues, err := check.Run(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if reason == "" && len(issues) == 0 {
			return
		}
		if reason == "" || len(issues) != 1 || issues[0].Code != health.CodeRootUnavailable ||
			issues[0].Subject != "root_folder:movies" || issues[0].Args["reason"] != reason {
			t.Fatalf("reason %q: %+v", reason, issues)
		}
	}
	requireReason("missing_marker")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := placement.CreateMarker(root, uuid.New()); err != nil {
		t.Fatal(err)
	}
	requireReason("marker_mismatch")
	if err := root.Remove(placement.RootMarker); err != nil {
		t.Fatal(err)
	}
	if err := placement.CreateMarker(root, want); err != nil {
		t.Fatal(err)
	}
	requireReason("")
}
