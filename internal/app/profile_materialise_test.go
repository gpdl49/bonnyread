package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcddatabase"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
)

// TestMaterialisedProfileIsEvaluated pulls a PCD database and checks that
// its profile and custom format reach the rows evaluation reads: listed by
// the profile API as read-only upstream rows, bindable to a movie slot,
// and scored by the compiled profile. A local override changes the score.
func TestMaterialisedProfileIsEvaluated(t *testing.T) {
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
	if row := h.core.store.Catalog.PcdDatabase.GetX(ctx, db.Id); row.Health != pcddatabase.HealthOk {
		t.Fatalf("database = %+v", row)
	}

	profiles := decode[gen.QualityProfiles](t, h.send("GET", "/api/v1/quality-profiles", "", cookieCredential(owner)))
	var profile gen.QualityProfile
	for _, p := range profiles.Items {
		if p.Name == "syn/1080p" {
			profile = p
		}
	}
	if profile.Origin != gen.QualityProfileOriginUpstream || profile.ProfileEntityId == nil || profile.Cutoff != "Bluray-1080p" ||
		len(profile.FormatScores) != 1 || profile.FormatScores[0].Score != -100 {
		t.Fatalf("materialised profile = %+v", profile)
	}
	formats := decode[gen.CustomFormats](t, h.send("GET", "/api/v1/custom-formats", "", cookieCredential(owner)))
	found := false
	for _, f := range formats.Items {
		found = found || f.Name == "syn/x265" && f.Origin == gen.CustomFormatOriginUpstream && f.ProfileEntityId != nil
	}
	if !found {
		t.Fatalf("materialised formats = %+v", formats.Items)
	}

	// The local CRUD API does not write materialised rows.
	r := httptest.NewRequest("DELETE", fmt.Sprintf("/api/v1/quality-profiles/%d", profile.Id), nil)
	r.RemoteAddr = "127.0.0.1:50000"
	r.Header.Set("Origin", identityOrigin)
	r.Header.Set("If-Match", fmt.Sprintf(`"%d"`, profile.Version))
	r.AddCookie(owner)
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, r)
	h.expect(rec, 409, "profile_entity_unsupported")

	// A movie slot binds the materialised profile, and evaluation scores
	// the format.
	h.expect(h.send("PUT", "/api/v1/slot-profiles/1080p", fmt.Sprintf(`{"profileId":%d}`, profile.Id), cookieCredential(owner)), 200, "")
	score := func() int {
		t.Helper()
		row := h.core.store.Catalog.QualityProfile.Query().Where(qualityprofile.ID(profile.Id)).OnlyX(ctx)
		compiled, err := moviework.CompileProfile(ctx, arr.Engine{}, h.core.store.Catalog, row)
		if err != nil {
			t.Fatal(err)
		}
		d := compiled.Evaluate(ctx, evaluate.Release{ID: "r1", Title: "Synthetic.Movie.2020.1080p.BluRay.x265-GRP", Protocol: "usenet", Seeders: -1, Leechers: -1},
			evaluate.Target{MovieTitle: "Synthetic Movie", MovieYear: 2020, Monitored: true}, evaluate.Options{Mode: evaluate.Interactive, Explain: true, Now: time.Now()})
		return d.Score
	}
	if got := score(); got != -100 {
		t.Fatalf("score = %d, want -100", got)
	}

	// A local override of the score is in effect at once.
	entity := decode[gen.ProfileEntity](t, h.send("GET", fmt.Sprintf("/api/v1/profile-entities/%d", *profile.ProfileEntityId), "", cookieCredential(owner)))
	var scorePath string
	for path := range entity.Effective {
		if strings.HasPrefix(path, "scores[") {
			scorePath = path
		}
	}
	entity.Effective[scorePath] = 25
	raw, err := json.Marshal(map[string]any{"doc": entity.Effective})
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	r = httptest.NewRequest("PUT", fmt.Sprintf("/api/v1/profile-entities/%d", entity.Id), strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:50000"
	r.Header.Set("Origin", identityOrigin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("If-Match", fmt.Sprintf(`"%d"`, entity.Revision))
	r.AddCookie(owner)
	rec = httptest.NewRecorder()
	h.handler.ServeHTTP(rec, r)
	h.expect(rec, 200, "")
	if got := score(); got != 25 {
		t.Fatalf("score after override = %d, want 25", got)
	}
}
