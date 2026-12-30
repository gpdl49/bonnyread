package app

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/bundled"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
)

func bytesOf(files map[string]string) map[string][]byte {
	out := make(map[string][]byte, len(files))
	for name, content := range files {
		out[name] = []byte(content)
	}
	return out
}

// queuedPcdSyncs counts queued pcd_sync jobs for a database.
func queuedPcdSyncs(t *testing.T, h *identityHarness, id int64) int {
	t.Helper()
	jobs, err := h.core.store.Queue.JobList(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, job := range jobs.Jobs {
		var args profiles.SyncArgs
		if job.Kind == "pcd_sync" && json.Unmarshal(job.EncodedArgs, &args) == nil && args.DatabaseID == id {
			n++
		}
	}
	return n
}

// TestProfileDefaultsSeedBundledThenGit seeds Local and the default
// database from a bundled snapshot without network (PRF-014 to PRF-016),
// then lets the queued link pull convert it to git with the same rows.
func TestProfileDefaultsSeedBundledThenGit(t *testing.T) {
	schemaFiles := pcdtest.SchemaFiles()
	schema := pcdtest.NewRepo(t)
	schemaCommit := schema.Commit("main", schemaFiles)
	schema.Tag("1.1.0", schemaCommit)
	pcd.AllowLocalRemotesForTests(schema.URL())
	repo := pcdtest.NewRepo(t)
	files := map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": pcdAppOps}
	c1 := repo.Commit("v2", files)

	previous := loadBundledSnapshot
	t.Cleanup(func() { loadBundledSnapshot = previous })
	loadBundledSnapshot = func() (*bundled.Snapshot, bool, error) {
		return &bundled.Snapshot{Repository: repo.URL(), Branch: "v2", Commit: c1, SchemaURL: schema.URL(),
			SchemaTag: "1.1.0", SchemaCommit: schemaCommit, Database: bytesOf(files), Schema: bytesOf(schemaFiles)}, true, nil
	}

	h := openIdentityApp(t, nil)
	owner := h.login()
	ctx := t.Context()
	if err := h.core.profileService().SeedProfileDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	rows := h.core.store.Catalog.PcdDatabase.Query().Order(pcddatabase.ByID()).AllX(ctx)
	if len(rows) != 2 || rows[0].ShortName != "local" || rows[0].Kind != pcddatabase.KindLocal || !rows[0].Writable {
		t.Fatalf("databases = %+v", rows)
	}
	db := rows[1]
	if db.ShortName != "dictionarry" || db.Kind != pcddatabase.KindBundled || db.PinnedCommit == nil || *db.PinnedCommit != c1 {
		t.Fatalf("default = %+v", db)
	}
	w := h.send("GET", fmt.Sprintf("/api/v1/profile-databases/%d", db.ID), "", cookieCredential(owner))
	h.expect(w, 200, "")
	if got := decode[gen.ProfileDatabase](t, w); got.EntityCount != 3 || got.SchemaVersion.MustGet() != "1.1.0" {
		t.Fatalf("bundled = %+v", got)
	}
	profile := h.core.store.Catalog.QualityProfile.Query().Where(qualityprofile.Name("dictionarry/1080p"), qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).OnlyX(ctx)
	if queuedPcdSyncs(t, h, db.ID) != 1 {
		t.Fatal("no link pull was queued")
	}

	// Seeding again does nothing.
	if err := h.core.profileService().SeedProfileDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	if n := h.core.store.Catalog.PcdDatabase.Query().CountX(ctx); n != 2 {
		t.Fatalf("databases after reseed = %d", n)
	}

	// The link pull finds the bundled commit and converts the database.
	result, err := h.core.profileService().PullProfileDatabase(ctx, db.ID, pcdpull.TriggerLink, "")
	if err != nil || result.Status != pcdpull.StatusNoChange {
		t.Fatalf("pull = %+v, %v", result, err)
	}
	if row := h.core.store.Catalog.PcdDatabase.GetX(ctx, db.ID); row.Kind != pcddatabase.KindGit || *row.PinnedCommit != c1 {
		t.Fatalf("converted = %+v", row)
	}
	if again := h.core.store.Catalog.QualityProfile.Query().Where(qualityprofile.Name("dictionarry/1080p"), qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).OnlyX(ctx); again.ID != profile.ID || again.Version != profile.Version {
		t.Fatalf("profile %+v became %+v", profile, again)
	}
}

// TestProfileDefaultsSeedWithoutSnapshot links the default database as git
// when the build bundles nothing; the queued pull fetches it.
func TestProfileDefaultsSeedWithoutSnapshot(t *testing.T) {
	previous := loadBundledSnapshot
	t.Cleanup(func() { loadBundledSnapshot = previous })
	loadBundledSnapshot = func() (*bundled.Snapshot, bool, error) { return nil, false, nil }

	h := openIdentityApp(t, nil)
	ctx := t.Context()
	if err := h.core.profileService().SeedProfileDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	db := h.core.store.Catalog.PcdDatabase.Query().Where(pcddatabase.ShortName("dictionarry")).OnlyX(ctx)
	if db.Kind != pcddatabase.KindGit || db.RepoURL == nil || *db.RepoURL != "https://github.com/Dictionarry-Hub/database" ||
		db.PinnedCommit != nil || db.ConflictStrategy != pcddatabase.ConflictStrategyOverride {
		t.Fatalf("default = %+v", db)
	}
	if queuedPcdSyncs(t, h, db.ID) != 1 {
		t.Fatal("no link pull was queued")
	}
	for _, def := range h.core.systemSchedules() {
		if def.Key == "system:pcd.defaults" && !def.Disabled {
			t.Fatal("the seed schedule runs without ProfileDatabaseDefaults")
		}
	}
}
