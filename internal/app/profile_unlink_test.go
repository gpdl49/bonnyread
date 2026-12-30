package app

import (
	"fmt"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// TestProfileDatabaseUnlinkOverHTTP: an in-use database is refused, then
// unlinked with its in-use profile moved to Local (PRF-013).
func TestProfileDatabaseUnlinkOverHTTP(t *testing.T) {
	schema := pcdtest.Schema(t)
	repo := pcdtest.NewRepo(t)
	repo.Commit("main", map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": pcdAppOps})
	h := openIdentityApp(t, nil)
	owner := cookieCredential(h.login())
	ctx := t.Context()
	h.core.store.Catalog.PcdDatabase.Create().SetName("Local").SetShortName("local").SetKind(pcddatabase.KindLocal).SetWritable(true).ExecX(ctx)

	w := h.send("POST", "/api/v1/profile-databases", fmt.Sprintf(`{"name":"Synthetic","shortName":"syn","repoUrl":%q}`, repo.URL()), owner)
	h.expect(w, 201, "")
	db := decode[gen.ProfileDatabase](t, w).Id
	if _, err := h.core.profileService().PullProfileDatabase(ctx, db, pcdpull.TriggerLink, ""); err != nil {
		t.Fatal(err)
	}
	entity := h.core.store.Catalog.PcdEntity.Query().Where(pcdentity.DatabaseID(db), pcdentity.Name("1080p")).OnlyIDX(ctx)
	qp := h.core.store.Catalog.QualityProfile.Query().Where(qualityprofile.PcdEntityID(entity), qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).OnlyX(ctx)
	h.core.store.Catalog.SlotProfile.Create().SetMediaKind("movie").SetSlot("default").SetQualityProfileID(qp.ID).ExecX(ctx)
	route := fmt.Sprintf("/api/v1/profile-databases/%d", db)

	h.addUser("member", user.RoleViewer)
	h.expect(h.send("DELETE", route, "", cookieCredential(h.loginAs("member"))), 403, "")
	h.expect(h.send("DELETE", route, "", owner), 409, "profile_database_in_use")
	w = h.send("DELETE", route+"?moveInUse=true", "", owner)
	h.expect(w, 200, "")
	result := decode[gen.ProfileDatabaseUnlinkResult](t, w)
	// The profile and the format it scores, with that format's regex.
	if result.Name != "Synthetic" || len(result.Moved) != 3 {
		t.Fatalf("unlink = %+v", result)
	}
	slot := h.core.store.Catalog.SlotProfile.Query().Where(slotprofile.Slot("default")).OnlyX(ctx)
	if name := h.core.store.Catalog.QualityProfile.GetX(ctx, slot.QualityProfileID).Name; name != "local/1080p" {
		t.Fatalf("slot profile = %s", name)
	}
	if len(h.audit("profile_database.unlinked")) != 1 {
		t.Fatal("unlink was not audited")
	}
	h.expect(h.send("GET", route, "", owner), 404, "not_found")
}
