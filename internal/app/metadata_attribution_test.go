package app

import (
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

// GET /api/v1/metadata/sources carries each source's attribution, key origin
// and health (MET-093, MET-096), and needs system:read.
func TestMetadataSourcesAPI(t *testing.T) {
	h := openIdentityApp(t, nil)
	h.login()
	h.addUser("ada", user.RoleAdmin)
	h.addUser("max", user.RoleManager)
	admin := cookieCredential(h.loginAs("ada"))
	manager := cookieCredential(h.loginAs("max"))

	list := func() map[gen.MetadataCredentialSource]gen.MetadataSourceInfo {
		t.Helper()
		w := h.send("GET", "/api/v1/metadata/sources", "", admin)
		h.expect(w, 200, "")
		body := decode[gen.MetadataSources](t, w)
		sources := map[gen.MetadataCredentialSource]gen.MetadataSourceInfo{}
		var order []gen.MetadataCredentialSource
		for _, source := range body.Sources {
			sources[source.Source] = source
			order = append(order, source.Source)
		}
		if !slices.Equal(order, []gen.MetadataCredentialSource{gen.Tvdb, gen.Tmdb}) {
			t.Fatalf("source order = %v", order)
		}
		return sources
	}
	got := list()
	tmdb, tvdb := got[gen.Tmdb], got[gen.Tvdb]
	if tmdb.Attribution.Notice != "This product uses the TMDB API but is not endorsed or certified by TMDB." ||
		tmdb.Attribution.Name != "TMDB" || tmdb.Attribution.LogoAsset == nil || *tmdb.Attribution.LogoAsset != "tmdb" ||
		!slices.Equal(tmdb.Attribution.Placement, []gen.MetadataSourceAttributionPlacement{"about", "provenance"}) {
		t.Errorf("TMDb attribution = %+v", tmdb.Attribution)
	}
	if tvdb.Attribution.Url != "https://thetvdb.com" || tvdb.Attribution.LogoAsset != nil {
		t.Errorf("TVDB attribution = %+v", tvdb.Attribution)
	}
	// A default build has no project keys.
	if tmdb.KeyOrigin != gen.MetadataCredentialOriginNone || tmdb.Health != gen.MetadataSourceInfoHealthDisabled ||
		tmdb.Quota != nil {
		t.Errorf("TMDb status = %+v", tmdb)
	}

	ctx := t.Context()
	catalog := h.core.store.Catalog
	if err := credentials.SetUser(ctx, catalog, "tmdb", credentials.KindAPIKey, "synthetic-tmdb-token"); err != nil {
		t.Fatal(err)
	}
	if got := list()[gen.Tmdb]; got.KeyOrigin != gen.MetadataCredentialOriginUser || got.Health != gen.MetadataSourceInfoHealthOk {
		t.Errorf("TMDb with a key = %+v", got)
	}
	if _, err := credentials.RecordValidation(ctx, catalog, "tmdb", credentials.OriginUser, "synthetic-tmdb-token",
		credentials.ValidationInvalid, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := list()[gen.Tmdb]; got.Health != gen.MetadataSourceInfoHealthDegraded {
		t.Errorf("TMDb with a rejected key = %+v", got)
	}
	h.expect(h.send("GET", "/api/v1/metadata/sources", "", manager), 403, "forbidden")
}
