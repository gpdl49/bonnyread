package pcdstore

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformat"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/customformatcondition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/delayprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pcdentity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/profilescore"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

var pcdRef = regexp.MustCompile(`\{(regex|custom_format):([^}]+)\}`)

// refDoc is a synthetic decoded aggregate whose keys and values may name
// other aggregates as {kind:name}; they become entity ids, or null when the
// name does not resolve.
func refDoc(t *testing.T, kind merge.Aggregate, name string, fields map[string]string) PcdPullDoc {
	t.Helper()
	return PcdPullDoc{Kind: kind, Name: name, Encode: func(resolve PcdResolver) (map[string]merge.Value, []model.PcdProblem, error) {
		sub := func(s string) string {
			return pcdRef.ReplaceAllStringFunc(s, func(m string) string {
				parts := pcdRef.FindStringSubmatch(m)
				if id, ok := resolve(merge.Aggregate(parts[1]), parts[2]); ok {
					return itoa(id)
				}
				return "null"
			})
		}
		out := map[string]merge.Value{"name": pcdValue(t, `"`+name+`"`)}
		for path, raw := range fields {
			out[sub(path)] = pcdValue(t, sub(raw))
		}
		return out, nil, nil
	}}
}

func profilesChanged(t *testing.T, s *testStore) int {
	t.Helper()
	n, err := s.Catalog.Event.Query().Where(event.Type("profiles.changed")).Count(t.Context())
	pcdCheck(t, err)
	return n
}

func TestPcdMaterialise(t *testing.T) {
	eachEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		s := openTestStore(t, ctx, t.TempDir(), config)
		db, err := s.LinkPcdDatabase(ctx, PcdLinkSpec{Name: "Synthetic", ShortName: "syn", RepoURL: "https://example.test/db"})
		pcdCheck(t, err)
		// A local custom format already holds one qualified name.
		pcdCheck(t, s.Catalog.CustomFormat.Create().SetName("syn/Taken").Exec(ctx))

		regex := refDoc(t, merge.AggregateRegex, "HDR10", map[string]string{"pattern": `"\\bHDR10\\b"`})
		broken := refDoc(t, merge.AggregateRegex, "Broken", map[string]string{"pattern": `"(?<"`})
		hdr := refDoc(t, merge.AggregateCustomFormat, "HDR", map[string]string{
			"include_in_rename":        "true",
			"description":              `"High dynamic range"`,
			"conditions[HDR10]":        `{"type":"release_title","domain":"*","negate":false,"required":true,"regex":{regex:HDR10}}`,
			"conditions[2160p]":        `{"type":"resolution","domain":"movie","negate":false,"required":false,"value":"2160p"}`,
			"conditions[Not Remux]":    `{"type":"quality_modifier","domain":"*","negate":true,"required":false,"value":"remux"}`,
			"conditions[Bad regex]":    `{"type":"release_group","domain":"*","negate":true,"required":false,"regex":{regex:Broken}}`,
			"conditions[Bad domain]":   `{"type":"source","domain":{"unknown":"prowlarr"},"negate":false,"required":false,"value":"bluray"}`,
			"conditions[Small]":        `{"type":"size","domain":"*","negate":false,"required":false,"min":1000,"max":5000}`,
			"conditions[Missing ref]":  `{"type":"edition","domain":"*","negate":false,"required":false,"regex":{regex:Nope}}`,
			"conditions[English only]": `{"type":"language","domain":"*","negate":false,"required":false,"value":"en","except":true}`,
		})
		taken := refDoc(t, merge.AggregateCustomFormat, "Taken", map[string]string{"include_in_rename": "false"})
		spare := refDoc(t, merge.AggregateCustomFormat, "Spare", map[string]string{"include_in_rename": "false"})
		items := `[{"quality":"Bluray-1080p","enabled":true,"cutoff":false},{"quality":"HDTV-480p","enabled":true,"cutoff":false},` +
			`{"group":{"name":"WEB 1080p","members":["WEBDL-1080p","WEBRip-1080p"]},"enabled":true,"cutoff":true},` +
			`{"quality":"HDTV-720p","enabled":false,"cutoff":false}]`
		profileFields := func(score string) map[string]string {
			return map[string]string{
				"items": items, "upgrades_allowed": "true", "min_cf_score": "5", "upgrade_until_score": "400",
				"upgrade_score_increment": "0", "language": `"en"`,
				"scores[{custom_format:HDR}][*]": score, "scores[{custom_format:HDR}][tv]": "50",
				"scores[{custom_format:Spare}][movie]": "7",
			}
		}
		profile := refDoc(t, merge.AggregateQualityProfile, "1080p", profileFields("100"))
		delay := refDoc(t, merge.AggregateDelayProfile, "Patient", map[string]string{
			"protocol": `{"preferred_protocol":"prefer_torrent"}`, "usenet_delay": "30", "torrent_delay": "5",
			"bypass": `{"bypass_if_highest_quality":true,"bypass_if_above_custom_format_score":true,"minimum_custom_format_score":250}`,
		})
		before := profilesChanged(t, s)
		applyPull(t, s, db, "c1", nil, regex, broken, hdr, taken, spare, profile, delay)
		if got := profilesChanged(t, s); got != before+1 {
			t.Fatalf("profiles.changed events = %d, want %d", got, before+1)
		}
		ids := map[string]int64{}
		for _, e := range s.Catalog.PcdEntity.Query().AllX(ctx) {
			ids[e.Name] = e.ID
		}
		// The regex that does not compile carries the decoder's problem.
		pcdCheck(t, s.Catalog.PcdEntity.UpdateOneID(ids["Broken"]).SetProblems([]model.PcdProblem{{Code: "pattern_compile"}}).Exec(ctx))
		_, err = func() (PcdMaterialised, error) {
			var out PcdMaterialised
			err := s.Transact(ctx, func(tx *store.Tx) error {
				var err error
				out, err = s.MaterialisePcd(ctx, tx, db)
				return err
			})
			return out, err
		}()
		pcdCheck(t, err)

		format := s.Catalog.CustomFormat.Query().Where(customformat.Name("syn/HDR")).OnlyX(ctx)
		if format.Origin != customformat.OriginUpstream || *format.PcdEntityID != ids["HDR"] || !format.IncludeInRename || format.Description != "High dynamic range" {
			t.Fatalf("custom format row = %+v", format)
		}
		conditions := s.Catalog.CustomFormatCondition.Query().Where(customformatcondition.CustomFormatID(format.ID)).
			Order(ent.Asc(customformatcondition.FieldPosition)).AllX(ctx)
		byName := map[string]*ent.CustomFormatCondition{}
		for _, c := range conditions {
			byName[c.Name] = c
		}
		if len(conditions) != 8 {
			t.Fatalf("conditions = %d", len(conditions))
		}
		if c := byName["HDR10"]; c.Type != "release_title" || !c.Required || !slices.Equal(c.Payload.Patterns, []string{`\bHDR10\b`}) {
			t.Fatalf("pattern condition = %+v", c)
		}
		if c := byName["2160p"]; c.Domain != "movie" || !slices.Equal(c.Payload.Values, []string{"2160p"}) {
			t.Fatalf("value condition = %+v", c)
		}
		// Radarr has no release types and Sonarr no quality modifiers.
		if c := byName["Not Remux"]; c.Domain != "movie" || !c.Negate {
			t.Fatalf("quality modifier condition = %+v", c)
		}
		if c := byName["English only"]; !c.Payload.Except || !slices.Equal(c.Payload.Values, []string{"en"}) {
			t.Fatalf("language condition = %+v", c)
		}
		if c := byName["Small"]; *c.Payload.Min != 1000 || *c.Payload.Max != 5000 {
			t.Fatalf("size condition = %+v", c)
		}
		// PRF-025: unusable conditions never match, whatever their negation.
		for _, name := range []string{"Bad regex", "Bad domain", "Missing ref"} {
			c := byName[name]
			if c.Negate || c.Domain != "*" {
				t.Fatalf("%s = %+v", name, c)
			}
			if !slices.Equal(c.Payload.Patterns, []string{neverPattern}) && !slices.Equal(c.Payload.Values, []string{neverValue}) {
				t.Fatalf("%s payload = %+v", name, c.Payload)
			}
		}
		hdrEntity := s.Catalog.PcdEntity.GetX(ctx, ids["HDR"])
		if n := countProblems(hdrEntity.Problems, "materialise_condition_unusable"); n != 3 {
			t.Fatalf("HDR problems = %+v", hdrEntity.Problems)
		}
		// The qualified name is taken by a local row: a problem, no row.
		if n := countProblems(s.Catalog.PcdEntity.GetX(ctx, ids["Taken"]).Problems, "materialise_name_taken"); n != 1 {
			t.Fatal("name collision not reported")
		}
		if s.Catalog.CustomFormat.Query().Where(customformat.PcdEntityID(ids["Taken"])).ExistX(ctx) {
			t.Fatal("colliding format materialised")
		}

		qp := s.Catalog.QualityProfile.Query().Where(qualityprofile.Name("syn/1080p"), qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).OnlyX(ctx)
		// Items are worst first; the unknown HDTV-480p is inert and dropped.
		var names []string
		for _, item := range qp.Items {
			names = append(names, item.Name)
		}
		if !slices.Equal(names, []string{"HDTV-720p", "WEB 1080p", "Bluray-1080p"}) || qp.Items[0].Allowed || qp.Cutoff != "WEB 1080p" {
			t.Fatalf("profile items = %+v cutoff %q", qp.Items, qp.Cutoff)
		}
		if qp.Origin != qualityprofile.OriginUpstream || qp.MediaKind != qualityprofile.MediaKindMovie || !qp.UpgradesAllowed ||
			qp.MinCfScore != 5 || qp.UpgradeUntilScore != 400 || qp.UpgradeScoreIncrement != 1 || qp.Language != "en" {
			t.Fatalf("profile row = %+v", qp)
		}
		scores := s.Catalog.ProfileScore.Query().Where(profilescore.QualityProfileID(qp.ID)).AllX(ctx)
		if len(scores) != 3 {
			t.Fatalf("scores = %+v", scores)
		}

		dp := s.Catalog.DelayProfile.Query().Where(delayprofile.Name("syn/Patient")).OnlyX(ctx)
		if dp.PreferredProtocol != delayprofile.PreferredProtocolTorrent || dp.UsenetDelaySeconds != 1800 || dp.TorrentDelaySeconds != 300 ||
			!dp.BypassIfHighestQuality || !dp.BypassIfAboveScore || dp.BypassMinScore != 250 || dp.Origin != delayprofile.OriginUpstream {
			t.Fatalf("delay row = %+v", dp)
		}

		// PRF-045: re-materialising an unchanged state writes nothing.
		before = profilesChanged(t, s)
		pcdCheck(t, s.Transact(ctx, func(tx *store.Tx) error {
			out, err := s.MaterialisePcd(ctx, tx, db)
			if err == nil && out.Changed {
				t.Errorf("unchanged state rematerialised: %+v", out)
			}
			return err
		}))
		if profilesChanged(t, s) != before {
			t.Fatal("unchanged state published profiles.changed")
		}

		// A local score override takes effect in the rows at once.
		state, err := s.ReadPcdEntity(ctx, ids["1080p"])
		pcdCheck(t, err)
		candidate := map[string]merge.Value{}
		for k, v := range state.Upstream {
			candidate[k] = v
		}
		candidate["scores["+itoa(ids["HDR"])+"][*]"] = pcdValue(t, "250")
		pcdCheck(t, s.Transact(ctx, func(tx *store.Tx) error {
			_, err := s.EditPcdEntity(ctx, tx, PcdEdit{EntityID: ids["1080p"], ExpectedRevision: state.Revision, Layer: merge.LayerLocal, Candidate: candidate})
			return err
		}))
		score := s.Catalog.ProfileScore.Query().Where(profilescore.QualityProfileID(qp.ID), profilescore.CustomFormatID(format.ID),
			profilescore.Domain("*")).OnlyX(ctx)
		if score.Score != 250 {
			t.Fatalf("overridden score = %d", score.Score)
		}
		if v := s.Catalog.QualityProfile.GetX(ctx, qp.ID).Version; v <= qp.Version {
			t.Fatalf("profile version %d did not move from %d", v, qp.Version)
		}
		if profilesChanged(t, s) != before+1 {
			t.Fatal("score override did not publish profiles.changed")
		}

		// A slot binds the profile and a local profile scores Spare. Upstream
		// then removes the profile, Spare and the delay profile: the bound
		// profile and the scored format are detached and keep their rows;
		// the unused delay profile is tombstoned and its row deleted.
		pcdCheck(t, s.Catalog.SlotProfile.Create().SetMediaKind("movie").SetSlot("default").SetQualityProfileID(qp.ID).Exec(ctx))
		local := s.Catalog.QualityProfile.Create().SetName("Local").SetItems([]model.QualityProfileItem{{Name: "Bluray-1080p", Qualities: []string{"Bluray-1080p"}, Allowed: true}}).
			SetCutoff("Bluray-1080p").SaveX(ctx)
		spareRow := s.Catalog.CustomFormat.Query().Where(customformat.PcdEntityID(ids["Spare"])).OnlyX(ctx)
		pcdCheck(t, s.Catalog.ProfileScore.Create().SetQualityProfileID(local.ID).SetCustomFormatID(spareRow.ID).SetScore(3).Exec(ctx))
		result := applyPull(t, s, db, "c2", nil, regex, broken, hdr, taken)
		if result.Stats.Detached != 2 || result.Stats.Removed != 1 {
			t.Fatalf("removal stats = %+v", result.Stats)
		}
		if e := s.Catalog.PcdEntity.GetX(ctx, ids["1080p"]); e.Origin != pcdentity.OriginDetached {
			t.Fatalf("bound profile entity = %+v", e)
		}
		if row := s.Catalog.QualityProfile.GetX(ctx, qp.ID); row.Origin != qualityprofile.OriginDetached {
			t.Fatalf("bound profile row = %+v", row)
		}
		if row := s.Catalog.CustomFormat.GetX(ctx, spareRow.ID); row.Origin != customformat.OriginDetached {
			t.Fatalf("scored format row = %+v", row)
		}
		if s.Catalog.DelayProfile.Query().Where(delayprofile.ID(dp.ID)).ExistX(ctx) {
			t.Fatal("unused delay profile kept")
		}
	})
}

func countProblems(problems []model.PcdProblem, code string) int {
	n := 0
	for _, p := range problems {
		if strings.EqualFold(p.Code, code) {
			n++
		}
	}
	return n
}
