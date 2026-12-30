package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// Synthetic presets; every name is invented for this test.
const presetApplyOps = `
INSERT INTO radarr_naming (name, rename, movie_format, movie_folder_format, replace_illegal_characters, colon_replacement_format) VALUES
 ('Lantern', 1, '{Movie Title} ({Release Year}) {Quality Full}', '{Movie Title} ({Release Year})', 0, 'spaceDash'),
 ('Broken', 1, '{Movie Title} ({Release Year}) {Harbor Token}', '{Movie Title} {Gull}', 1, 'smart');
INSERT INTO sonarr_naming (name, rename, standard_episode_format, daily_episode_format, anime_episode_format, series_folder_format, season_folder_format, replace_illegal_characters, colon_replacement_format, multi_episode_style) VALUES
 ('Lantern', 1, '{Series Title} - S{season:00}E{episode:00}', '{Series Title} - {Air-Date}', '{Series Title} - {absolute:000}', '{Series TitleYear}', 'Season {season:00}', 1, 4, 2);
INSERT INTO radarr_media_settings (name, propers_repacks, enable_media_info) VALUES ('Lantern', 'doNotUpgradeAutomatically', 1);
INSERT INTO radarr_quality_definitions (name, quality_name, min_size, max_size, preferred_size) VALUES
 ('Lantern', 'Bluray-1080p', 5, 0, 95),
 ('Lantern', 'WEBDL-1080p', 4, 120, 80),
 ('Lantern', 'HDTV-720p', 50, 100, 10);
`

const presetChangeOps = `
UPDATE radarr_naming SET movie_format = '{Movie CleanTitle} ({Release Year})' WHERE name = 'Lantern';
UPDATE radarr_media_settings SET propers_repacks = 'doNotPrefer' WHERE name = 'Lantern';
UPDATE radarr_quality_definitions SET min_size = 9 WHERE name = 'Lantern' AND quality_name = 'WEBDL-1080p';
`

func TestApplyProfilePresets(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { checkApplyProfilePresets(t, false) })
	t.Run("postgres", func(t *testing.T) { checkApplyProfilePresets(t, true) })
}

func checkApplyProfilePresets(t *testing.T, postgres bool) {
	schema := pcdtest.Schema(t)
	repo := pcdtest.NewRepo(t)
	repo.Commit("v2", map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": presetApplyOps})

	var dsn string
	if postgres {
		dsn = storetest.PostgresDSN(t)
	}
	h := openIdentityApp(t, func(config *Config) {
		config.TVLibraryDir = filepath.Join(filepath.Dir(config.StateDir), "series")
		if err := os.Mkdir(config.TVLibraryDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if postgres {
			config.Database = store.PostgreSQL(dsn)
		}
	})
	ctx := t.Context()
	owner := cookieCredential(h.login())
	h.addUser("member", user.RoleMember)
	member := cookieCredential(h.loginAs("member"))

	w := h.send("POST", "/api/v1/profile-databases",
		fmt.Sprintf(`{"name":"Synthetic","shortName":"syn","repoUrl":%q,"branch":"v2","strategy":"ask"}`, repo.URL()), owner)
	h.expect(w, 201, "")
	database := decode[gen.ProfileDatabase](t, w).Id
	pull := func() {
		t.Helper()
		result, err := h.core.profileService().PullProfileDatabase(ctx, database, pcdpull.TriggerManual, "")
		if err != nil || result.Status != pcdpull.StatusApplied {
			t.Fatalf("pull = %+v, %v", result, err)
		}
	}
	pull()

	get := func(route string) string {
		t.Helper()
		w := h.send("GET", route, "", owner)
		h.expect(w, 200, "")
		return w.Body.String()
	}
	presetIDs := map[string]int64{}
	for _, p := range h.core.store.Catalog.NamingPreset.Query().AllX(ctx) {
		presetIDs["naming/"+string(p.Kind)+"/"+p.Name] = p.ID
	}
	namingRoute := func(name string) string {
		return fmt.Sprintf("/api/v1/naming-presets/%d/apply", presetIDs["naming/"+name])
	}
	mediaRoute := fmt.Sprintf("/api/v1/media-settings-presets/%d/apply", h.core.store.Catalog.MediaSettingsPreset.Query().OnlyIDX(ctx))
	sizeRoute := fmt.Sprintf("/api/v1/quality-size-presets/%d/apply", h.core.store.Catalog.QualitySizePreset.Query().OnlyIDX(ctx))

	// Permissions and unknown presets.
	for _, route := range []string{namingRoute("movie/syn/Lantern"), mediaRoute, sizeRoute} {
		h.expect(h.send("POST", route, "", member), 403, "forbidden")
	}
	for _, list := range []string{"naming-presets", "media-settings-presets", "quality-size-presets"} {
		h.expect(h.send("POST", "/api/v1/"+list+"/999999/apply", "", owner), 404, "not_found")
	}

	// A token this server does not have refuses the whole apply.
	schemes := h.core.store.Catalog.NamingScheme.Query().CountX(ctx)
	w = h.send("POST", namingRoute("movie/syn/Broken"), "", owner)
	h.expect(w, 422, "invalid_naming_scheme")
	for _, token := range []string{"{Harbor Token}", "{Gull}"} {
		if !strings.Contains(w.Body.String(), token) {
			t.Fatalf("refusal does not name %s: %s", token, w.Body)
		}
	}
	if n := h.core.store.Catalog.NamingScheme.Query().CountX(ctx); n != schemes || len(h.audit("naming.preset_applied")) != 0 {
		t.Fatalf("a refused apply wrote %d schemes", n-schemes)
	}

	apply := func(route string) string {
		t.Helper()
		w := h.send("POST", route, "", owner)
		h.expect(w, 200, "")
		return w.Body.String()
	}
	applyNaming := func(name string) gen.NamingPresetApplyResult {
		t.Helper()
		w := h.send("POST", namingRoute(name), "", owner)
		h.expect(w, 200, "")
		return decode[gen.NamingPresetApplyResult](t, w)
	}

	movie := applyNaming("movie/syn/Lantern")
	if !movie.Assigned || movie.Scheme.Name != "syn/Lantern" || len(movie.Skipped) != 0 ||
		movie.Scheme.Templates.File != "{Movie Title} ({Release Year}) {Quality Full}" ||
		movie.Scheme.Templates.ContainerFolder != "{Movie Title} ({Release Year})" ||
		movie.Scheme.Options.ColonMode != "space_dash" || movie.Scheme.Options.IllegalMode != "delete" || !movie.Scheme.Options.Rename {
		t.Fatalf("movie naming = %+v", movie)
	}
	if source := movie.Scheme.SourcePreset; source == nil || source.Source != gen.ProfileDatabasePreset ||
		*source.Database != "syn" || *source.PresetName != "syn/Lantern" || *source.Commit == "" {
		t.Fatalf("source = %+v", source)
	}
	if got := get("/api/v1/naming/assignment?kind=movie"); !strings.Contains(got, `"effectiveSchemeId":"`+movie.Scheme.Id+`"`) {
		t.Fatalf("assignment = %s", got)
	}
	// Applying again reuses the scheme.
	if again := applyNaming("movie/syn/Lantern"); again.Scheme.Id != movie.Scheme.Id {
		t.Fatalf("second apply made %s", again.Scheme.Id)
	}

	series := applyNaming("tv/syn/Lantern")
	if !series.Assigned || series.Scheme.Kind != gen.NamingSchemeKindTV || len(series.Skipped) != 0 ||
		series.Scheme.Templates.File != "{Series Title} - S{season:00}E{episode:00}" ||
		series.Scheme.Templates.ContainerFolder != "{Series TitleYear}" || *series.Scheme.Templates.SeasonFolder != "Season {season:00}" ||
		series.Scheme.Options.ColonMode != "smart" || series.Scheme.Options.IllegalMode != "replace" || *series.Scheme.Options.RangeStyle != "repeat" {
		t.Fatalf("series naming = %+v", series)
	}
	if got := get("/api/v1/naming/assignment?kind=tv"); !strings.Contains(got, `"effectiveSchemeId":"`+series.Scheme.Id+`"`) {
		t.Fatalf("assignment = %s", got)
	}

	var media gen.MediaSettingsPresetApplyResult
	w = h.send("POST", mediaRoute, "", owner)
	h.expect(w, 200, "")
	media = decode[gen.MediaSettingsPresetApplyResult](t, w)
	if media.Settings.PropersRepacks != gen.DoNotUpgrade || media.Settings.MediaKind != "movie" ||
		len(media.Skipped) != 1 || media.Skipped[0].Field != "enableMediaInfo" {
		t.Fatalf("media settings = %+v", media)
	}

	w = h.send("POST", sizeRoute, "", owner)
	h.expect(w, 200, "")
	sizes := decode[gen.QualitySizePresetApplyResult](t, w)
	if len(sizes.Items) != 2 || len(sizes.Skipped) != 1 || sizes.Skipped[0].Field != "HDTV-720p" {
		t.Fatalf("sizes = %+v", sizes)
	}
	bluray := sizes.Items[slices.IndexFunc(sizes.Items, func(q gen.QualitySize) bool { return q.QualityId == "Bluray-1080p" })]
	if bluray.MinMbPerMinute != 5 || bluray.PreferredMbPerMinute != 95 || !bluray.MaxMbPerMinute.IsNull() {
		t.Fatalf("bluray = %+v", bluray)
	}

	audits := map[string]int{"naming.preset_applied": 3, "media_settings.preset_applied": 1, "quality_size.preset_applied": 1}
	for action, want := range audits {
		rows := h.audit(action)
		if len(rows) != want {
			t.Fatalf("%s audits = %d, want %d", action, len(rows), want)
		}
		source, _ := rows[0].Diff["source"].(map[string]any)
		if source["database"] != "syn" || source["preset"] != "syn/Lantern" || source["commit"] == nil || source["entityId"] == nil {
			t.Fatalf("%s source = %+v", action, rows[0].Diff)
		}
	}

	// A later pull changes the presets and leaves the settings alone.
	settings := func() string {
		t.Helper()
		return get("/api/v1/naming/schemes?kind=movie") + get("/api/v1/settings/media") + get("/api/v1/quality-sizes")
	}
	before := settings()
	repo.Commit("v2", map[string]string{"pcd.json": pcdtest.Manifest(schema, "1.1.0"), "ops/0.base.sql": presetApplyOps, "ops/1.change.sql": presetChangeOps})
	pull()
	if got := get("/api/v1/media-settings-presets"); !strings.Contains(got, "DoNotPrefer") {
		t.Fatalf("the pull did not change the preset: %s", got)
	}
	if after := settings(); after != before {
		t.Fatalf("a pull changed settings:\n%s\n%s", before, after)
	}

	// Applying the changed preset keeps the earlier scheme.
	changed := apply(namingRoute("movie/syn/Lantern"))
	if !strings.Contains(changed, `"name":"syn/Lantern (2)"`) || !strings.Contains(get("/api/v1/naming/schemes?kind=movie"), movie.Scheme.Id) {
		t.Fatalf("changed preset = %s", changed)
	}
}
