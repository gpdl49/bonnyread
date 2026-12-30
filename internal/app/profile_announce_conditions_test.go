package app

import (
	"fmt"
	"slices"
	"testing"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdpull"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
)

const pcdAnnounceOps = `
INSERT INTO regular_expressions (name, pattern) VALUES ('Crew', '^crew$');
INSERT INTO custom_formats (name) VALUES ('Trusted');
INSERT INTO custom_format_conditions (custom_format_name, name, type, arr_type, negate, required) VALUES
 ('Trusted', 'uploader', 'uploader', 'all', 0, 1),
 ('Trusted', 'half off', 'freeleech_percent', 'all', 0, 1),
 ('Trusted', 'category', 'category', 'all', 0, 1);
INSERT INTO bx_condition_patterns VALUES ('Trusted', 'uploader', 'Crew');
INSERT INTO bx_condition_ranges VALUES ('Trusted', 'half off', 50, NULL);
INSERT INTO bx_condition_values VALUES ('Trusted', 'category', 'Movies/HD (x264)');
INSERT INTO quality_profiles (name, upgrade_score_increment) VALUES ('1080p', 1);
INSERT INTO quality_profile_qualities (quality_profile_name, quality_name, position, enabled, upgrade_until) VALUES ('1080p', 'Bluray-1080p', 0, 1, 1);
INSERT INTO quality_profile_custom_formats VALUES ('1080p', 'Trusted', 'all', 25);
`

// Pulled announce-metadata conditions score a release that announced the
// matching facts (PRF-069, EVL-030).
func TestPcdAnnounceConditionsEvaluate(t *testing.T) {
	schema, extension := pcdtest.Schema(t), pcdtest.Extension(t)
	repo := pcdtest.NewRepo(t)
	repo.Commit("main", map[string]string{
		"pcd.json":       pcdtest.ManifestWithExtension(schema, "1.1.0", extension, "^0.1.0"),
		"ops/0.base.sql": pcdAnnounceOps,
	})
	h := openIdentityApp(t, nil)
	owner := h.login()
	ctx := t.Context()
	w := h.send("POST", "/api/v1/profile-databases", fmt.Sprintf(`{"name":"Synthetic","shortName":"syn","repoUrl":%q}`, repo.URL()), cookieCredential(owner))
	h.expect(w, 201, "")
	result, err := h.core.profileService().PullProfileDatabase(ctx, decode[gen.ProfileDatabase](t, w).Id, pcdpull.TriggerLink, "")
	if err != nil || result.Status != pcdpull.StatusApplied {
		t.Fatalf("pull = %+v, %v", result, err)
	}
	row := h.core.store.Catalog.QualityProfile.Query().Where(qualityprofile.Name("syn/1080p"),
		qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).OnlyX(ctx)
	compiled, err := moviework.CompileProfile(ctx, arr.Engine{}, h.core.store.Catalog, row)
	if err != nil {
		t.Fatal(err)
	}
	score := func(uploader, downloadFactor, category string) int {
		release := acquisition.Release{Title: "Quiet Harbour 2020 1080p BluRay x264-GRP", Size: 8 << 30,
			Protocol: "torrent", Attributes: map[string]string{}}
		for name, value := range map[string]string{irc.AttrUploader: uploader, irc.AttrDownloadFactor: downloadFactor, irc.AttrCategory: category} {
			if value != "" {
				release.Attributes[name] = value
			}
		}
		d := compiled.Evaluate(ctx, evaluation.EvaluateRelease("r", "ix", release),
			evaluate.Target{MovieTitle: "Quiet Harbour", MovieYear: 2020, Monitored: true}, evaluate.Options{})
		if !d.Matched {
			t.Fatalf("decision = %+v", d)
		}
		if d.Score != 0 && !slices.Equal(d.Formats, []evaluate.FormatScore{{Name: "syn/Trusted", Score: 25}}) {
			t.Fatalf("formats = %+v", d.Formats)
		}
		return d.Score
	}
	const category = "movies/hd (x264)"
	if got := score("Crew", "0", category); got != 25 {
		t.Fatalf("matching announce scored %d", got)
	}
	for name, got := range map[string]int{
		"other uploader":     score("crewmate", "0", category),
		"unknown uploader":   score("", "0", category),
		"not freeleech":      score("Crew", "1", category),
		"unknown freeleech":  score("Crew", "", category),
		"category substring": score("Crew", "0", "Movies/HD (x264) Extra"),
	} {
		if got != 0 {
			t.Errorf("%s scored %d", name, got)
		}
	}
}
