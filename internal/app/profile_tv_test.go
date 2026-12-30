package app

import (
	"fmt"
	"testing"

	tvkind "github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// TestMaterialisedProfileBindsTVSlot checks that a PCD profile materialises
// a TV row (PRF-085), listed with mediaKind=tv, and that a TV slot takes it
// as its default profile for new placements (PRF-084).
func TestMaterialisedProfileBindsTVSlot(t *testing.T) {
	schema := pcdtest.Schema(t)
	repo := pcdtest.NewRepo(t)
	repo.Commit("v2", map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": pcdAppOps})

	h := openIdentityApp(t, nil)
	owner := h.login()
	ctx := t.Context()
	w := h.send("POST", "/api/v1/profile-databases", fmt.Sprintf(`{"name":"Synthetic","shortName":"syn","repoUrl":%q,"branch":"v2"}`, repo.URL()), cookieCredential(owner))
	h.expect(w, 201, "")
	db := decode[gen.ProfileDatabase](t, w)
	if _, err := h.core.profileService().PullProfileDatabase(ctx, db.Id, pcdpull.TriggerLink, ""); err != nil {
		t.Fatal(err)
	}
	find := func(kind string) gen.QualityProfile {
		t.Helper()
		list := decode[gen.QualityProfiles](t, h.send("GET", "/api/v1/quality-profiles"+kind, "", cookieCredential(owner)))
		for _, p := range list.Items {
			if p.Name == "syn/1080p" {
				return p
			}
		}
		t.Fatalf("syn/1080p not listed for %q: %+v", kind, list.Items)
		return gen.QualityProfile{}
	}
	movie, tv := find(""), find("?mediaKind=tv")
	if tv.Id == movie.Id || tv.MediaKind != "tv" || movie.MediaKind != "movie" || *tv.ProfileEntityId != *movie.ProfileEntityId ||
		len(tv.FormatScores) != len(movie.FormatScores) {
		t.Fatalf("movie %+v, tv %+v", movie, tv)
	}
	h.expect(h.send("GET", "/api/v1/quality-profiles?mediaKind=music", "", cookieCredential(owner)), 400, "")

	if err := h.core.store.Catalog.SlotDefinition.Create().SetID(tvkind.MonitoringSlotID).SetName("HD").SetMediaKind(slotdefinition.MediaKindTv).
		SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("HD").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	before := decode[gen.TVSlotProfiles](t, h.send("GET", "/api/v1/tv-slot-profiles", "", cookieCredential(owner)))
	if len(before.Items) != 1 || before.Items[0].ProfileId.IsSpecified() && !before.Items[0].ProfileId.IsNull() {
		t.Fatalf("unlinked tv slots = %+v", before.Items)
	}
	route := "/api/v1/tv-slot-profiles/" + tvkind.MonitoringSlotID
	h.expect(h.send("PUT", route, fmt.Sprintf(`{"profileId":%d}`, movie.Id), cookieCredential(owner)), 422, "invalid_profile")
	h.expect(h.send("PUT", "/api/v1/tv-slot-profiles/nope", fmt.Sprintf(`{"profileId":%d}`, tv.Id), cookieCredential(owner)), 404, "not_found")
	w = h.send("PUT", route, fmt.Sprintf(`{"profileId":%d}`, tv.Id), cookieCredential(owner))
	h.expect(w, 200, "")
	if link := decode[gen.TVSlotProfile](t, w); link.Slot != "HD" || link.ProfileId.MustGet() != tv.Id {
		t.Fatalf("link = %+v", link)
	}
	list := decode[gen.TVSlotProfiles](t, h.send("GET", "/api/v1/tv-slot-profiles", "", cookieCredential(owner)))
	if len(list.Items) != 1 || list.Items[0].ProfileName.MustGet() != "syn/1080p" {
		t.Fatalf("tv slot links = %+v", list.Items)
	}
	if profile, err := tvkind.ConfiguredProfile(ctx, h.core.store.Catalog); err != nil || profile.ID != tv.Id {
		t.Fatalf("configured TV profile = %+v %v", profile, err)
	}
}
