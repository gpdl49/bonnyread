package app

import (
	"fmt"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
)

// TestProfileDatabaseExtensionDependency: a database whose manifest
// declares the extension schema pulls with it, records its version, caches
// its tree and is reported as not Profilarr-compatible; dropping the
// dependency clears the flag (PRF-067, PRF-068).
func TestProfileDatabaseExtensionDependency(t *testing.T) {
	schema := pcdtest.Schema(t)
	extension := pcdtest.Extension(t)
	repo := pcdtest.NewRepo(t)
	repo.Commit("v2", map[string]string{"pcd.json": pcdtest.ManifestWithExtension(schema, "1.1.0", extension, "^0.1.0"),
		"ops/0.base.sql": pcdAppOps + "INSERT INTO bx_autograb_rules (name, identity_policy) VALUES ('Racing', 'episode');\n"})

	h := openIdentityApp(t, nil)
	owner := h.login()
	ctx := t.Context()
	w := h.send("POST", "/api/v1/profile-databases", fmt.Sprintf(`{"name":"Synthetic","shortName":"syn","repoUrl":%q,"branch":"v2"}`, repo.URL()), cookieCredential(owner))
	h.expect(w, 201, "")
	db := decode[gen.ProfileDatabase](t, w)
	if !db.ProfilarrCompatible || !db.ExtensionVersion.IsNull() {
		t.Fatalf("before the first pull = %+v", db)
	}
	if result, err := h.core.profileService().PullProfileDatabase(ctx, db.Id, pcdpull.TriggerLink, ""); err != nil || result.Status != pcdpull.StatusApplied {
		t.Fatalf("pull = %+v, %v", result, err)
	}
	w = h.send("GET", fmt.Sprintf("/api/v1/profile-databases/%d", db.Id), "", cookieCredential(owner))
	h.expect(w, 200, "")
	db = decode[gen.ProfileDatabase](t, w)
	if db.ProfilarrCompatible || db.ExtensionVersion.MustGet() != "0.1.0" {
		t.Fatalf("after the pull = %+v", db)
	}
	if _, files, ok, err := h.core.pcdRepository().LoadPcdDependency(ctx, pcd.ExtensionSchemaURL, "0.1.0"); err != nil || !ok || len(files["ops/0.schema.sql"]) == 0 {
		t.Fatalf("cached extension = %v %v", ok, err)
	}

	repo.Commit("v2", map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": pcdAppOps})
	if result, err := h.core.profileService().PullProfileDatabase(ctx, db.Id, pcdpull.TriggerManual, ""); err != nil || result.Status != pcdpull.StatusApplied {
		t.Fatalf("second pull = %+v, %v", result, err)
	}
	if row := h.core.store.Catalog.PcdDatabase.GetX(ctx, db.Id); row.ExtensionVersion != nil {
		t.Fatalf("extension version after dropping it = %v", *row.ExtensionVersion)
	}
}
