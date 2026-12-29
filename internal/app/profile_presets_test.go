package app

import (
	"fmt"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

func TestProfilePresetListingsOverHTTP(t *testing.T) {
	f := openPcdHTTP(t)
	owner := f.h.login()
	f.h.addUser("member", user.RoleMember)
	f.h.addUser("manager", user.RoleManager)
	member := f.h.loginAs("member")
	manager := f.h.loginAs("manager")
	routes := []string{"/api/v1/naming-presets", "/api/v1/media-settings-presets", "/api/v1/quality-size-presets"}
	for _, route := range routes {
		expectPcd(t, f.do(t, "GET", route, "", "", nil), 401, "")
		expectPcd(t, f.do(t, "GET", route, "", "", member), 403, "forbidden")
		got := f.do(t, "GET", route, "", "", manager)
		expectPcd(t, got, 200, "")
		if got.body != `{"items":[]}`+"\n" {
			t.Fatalf("%s = %q", route, got.body)
		}
		expectPcd(t, f.do(t, "GET", route+"?mediaKind=music", "", "", owner), 400, "")
	}

	create := fmt.Sprintf("/api/v1/profile-databases/%d/entities", f.databaseID(t))
	post := func(kind string, doc map[string]string, status int, code string) {
		t.Helper()
		body := `{"kind":"` + kind + `",` + docJSON(doc)[1:]
		expectPcd(t, f.do(t, "POST", create, "", body, owner), status, code)
	}
	post("naming", map[string]string{"name": `"movie/Plain"`, "rename": "true", "replace_illegal_characters": "false",
		"colon_replacement_format": `"smart"`, "movie_format": `"{Movie Title}"`, "movie_folder_format": `"{Movie Title}"`}, 201, "")
	post("media_settings", map[string]string{"name": `"tv/Plain"`, "propers_repacks": `"DoNotPrefer"`, "enable_media_info": "true"}, 201, "")
	post("quality_size", map[string]string{"name": `"movie/Plain"`, "rows[Bluray-1080p]": `{"min":5.5,"max":0,"preferred":95}`}, 201, "")
	// PRF-035: the PCD constraints hold on a write.
	post("naming", map[string]string{"name": `"Unkinded"`}, 422, "invalid_profile_entity")
	post("media_settings", map[string]string{"name": `"movie/Bad"`, "propers_repacks": `"Sometimes"`, "enable_media_info": "true"}, 422, "invalid_profile_entity")
	post("quality_size", map[string]string{"name": `"movie/Empty"`}, 422, "invalid_profile_entity")

	get := func(route string) pcdResponse {
		t.Helper()
		got := f.do(t, "GET", route, "", "", owner)
		expectPcd(t, got, 200, "")
		return got
	}
	naming := decodePcd[gen.NamingPresets](t, get("/api/v1/naming-presets?mediaKind=movie")).Items
	if len(naming) != 1 || naming[0].Name != "syn/Plain" || naming[0].MediaKind != "movie" || !naming[0].Rename ||
		naming[0].MovieFormat.MustGet() != "{Movie Title}" || !naming[0].StandardFormat.IsNull() || naming[0].ColonReplacement.MustGet() != "smart" {
		t.Fatalf("naming = %+v", naming)
	}
	if other := decodePcd[gen.NamingPresets](t, get("/api/v1/naming-presets?mediaKind=tv")).Items; len(other) != 0 {
		t.Fatalf("tv naming = %+v", other)
	}
	media := decodePcd[gen.MediaSettingsPresets](t, get("/api/v1/media-settings-presets")).Items
	if len(media) != 1 || media[0].MediaKind != "tv" || media[0].PropersRepacks.MustGet() != "DoNotPrefer" || !media[0].EnableMediaInfo {
		t.Fatalf("media settings = %+v", media)
	}
	sizes := decodePcd[gen.QualitySizePresets](t, get("/api/v1/quality-size-presets")).Items
	if len(sizes) != 1 || len(sizes[0].Qualities) != 1 || sizes[0].Qualities[0] != (gen.QualitySizeLimits{Quality: "Bluray-1080p", Min: 5.5, Preferred: 95}) {
		t.Fatalf("quality sizes = %+v", sizes)
	}
}
