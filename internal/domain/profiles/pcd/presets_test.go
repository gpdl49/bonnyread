package pcd

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/validate"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const presetOps = `
INSERT INTO radarr_naming (name, rename, movie_format, movie_folder_format, replace_illegal_characters, colon_replacement_format)
  VALUES ('Default', 1, '{Movie Title}', '{Movie Title} ({Release Year})', 0, 'spaceDash');
INSERT INTO sonarr_naming (name, rename, standard_episode_format, daily_episode_format, anime_episode_format, series_folder_format,
  season_folder_format, replace_illegal_characters, colon_replacement_format, multi_episode_style)
  VALUES ('Default', 0, 'std', 'daily', 'anime', 'series', 'Season {season:00}', 1, 4, 5);
INSERT INTO radarr_media_settings (name, propers_repacks, enable_media_info) VALUES ('Default', 'doNotUpgradeAutomatically', 0);
INSERT INTO sonarr_media_settings (name) VALUES ('Default');
INSERT INTO radarr_quality_definitions (name, quality_name, min_size, max_size, preferred_size)
  VALUES ('Sizes', 'Bluray-1080p', 5.5, 0, 95), ('Sizes', 'HDTV-720p', 1, 100, 90);
INSERT INTO sonarr_quality_definitions (name, quality_name, min_size, max_size, preferred_size)
  VALUES ('Sizes', 'WEBDL-1080p', 2, 130, 95);
`

func preparePresets(t *testing.T) (*testRepo, *testRepo, *Prepared, map[Key]int64, map[Key]map[string]merge.Value) {
	t.Helper()
	schema := schemaRepo(t)
	db := newRepo(t)
	db.commit("v2", map[string]string{"pcd.json": manifestFor(schema, "^1.0"), "ops/0.base.sql": presetOps})
	p, err := Prepare(context.Background(), Remote{URL: db.url()}, Target{Branch: "v2"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[Key]int64{}
	for i, d := range p.Docs {
		ids[Key{d.Kind, d.Name}] = int64(i + 1)
	}
	docs := encodeAll(t, p, func(merge.Aggregate, string) (int64, bool) { return 0, false })
	return schema, db, p, ids, docs
}

func TestPrepareDecodesPresets(t *testing.T) {
	schema, db, p, _, docs := preparePresets(t)
	if len(p.Notices) != 0 {
		t.Fatalf("notices = %v", p.Notices)
	}
	for _, d := range p.Docs {
		if len(d.Problems) != 0 {
			t.Fatalf("%s %q problems = %v", d.Kind, d.Name, d.Problems)
		}
	}
	got := map[Key]map[string]string{}
	for k, doc := range docs {
		got[k] = map[string]string{}
		for path, v := range doc {
			got[k][path] = v.String()
		}
		// PRF-035: what upstream holds is a valid write.
		if problems := validate.Validate(nil, 0, k.Kind, doc); len(problems) != 0 {
			t.Fatalf("%s %q is invalid: %v", k.Kind, k.Name, problems)
		}
	}
	want := map[Key]map[string]string{
		{merge.AggregateNaming, "movie/Default"}: {"name": `"movie/Default"`, "rename": "true", "replace_illegal_characters": "false",
			"colon_replacement_format": `"space_dash"`, "movie_format": `"{Movie Title}"`, "movie_folder_format": `"{Movie Title} ({Release Year})"`},
		{merge.AggregateNaming, "tv/Default"}: {"name": `"tv/Default"`, "rename": "false", "replace_illegal_characters": "true",
			"colon_replacement_format": `"smart"`, "multi_episode_style": `"prefixed_range"`, "standard_episode_format": `"std"`,
			"daily_episode_format": `"daily"`, "anime_episode_format": `"anime"`, "series_folder_format": `"series"`,
			"season_folder_format": `"Season {season:00}"`},
		{merge.AggregateMediaSettings, "movie/Default"}: {"name": `"movie/Default"`, "propers_repacks": `"DoNotUpgrade"`, "enable_media_info": "false"},
		{merge.AggregateMediaSettings, "tv/Default"}:    {"name": `"tv/Default"`, "propers_repacks": `"DoNotPrefer"`, "enable_media_info": "true"},
		{merge.AggregateQualitySize, "movie/Sizes"}: {"name": `"movie/Sizes"`,
			"rows[Bluray-1080p]": `{"max":0,"min":5.5,"preferred":95}`, "rows[HDTV-720p]": `{"max":100,"min":1,"preferred":90}`},
		{merge.AggregateQualitySize, "tv/Sizes"}: {"name": `"tv/Sizes"`, "rows[WEBDL-1080p]": `{"max":130,"min":2,"preferred":95}`},
	}
	if len(got) != len(want) {
		t.Fatalf("docs = %v", got)
	}
	for k, doc := range want {
		if !mapsEqual(got[k], doc) {
			t.Errorf("%v = %v, want %v", k, got[k], doc)
		}
	}

	// PRF-028/029: renames of the preset tables, including a chain over a
	// quality-definition set of several rows.
	renames := `UPDATE radarr_quality_definitions SET name = 'Big' WHERE name = 'Sizes';
UPDATE radarr_quality_definitions SET name = 'Bigger' WHERE name = 'Big';
UPDATE sonarr_naming SET name = 'Shows' WHERE name = 'Default';`
	c2 := db.commit("v2", map[string]string{"pcd.json": manifestFor(schema, "^1.0"), "ops/0.base.sql": presetOps, "ops/1.rename.sql": renames})
	p2, err := Prepare(context.Background(), Remote{URL: db.url()}, Target{Commit: c2}, nil, p.AppliedOps)
	if err != nil {
		t.Fatal(err)
	}
	wantRenames := []model.PcdRename{
		{Kind: "naming", OldName: "tv/Default", NewName: "tv/Shows", Journal: true},
		{Kind: "quality_size", OldName: "movie/Sizes", NewName: "movie/Bigger", Journal: true},
	}
	if !slices.Equal(p2.Renames, wantRenames) {
		t.Fatalf("renames = %+v", p2.Renames)
	}
}

// PRF-058/PRF-059 for presets: create, edit, rename and delete replay to the
// intended docs.
func TestEmitPresetsRoundTrip(t *testing.T) {
	ctx := context.Background()
	_, _, p, ids, before := preparePresets(t)
	after := maps.Clone(before)
	for k := range after {
		after[k] = maps.Clone(after[k])
	}
	names := map[int64]string{}
	for k, id := range ids {
		names[id] = k.Name
	}
	movieNaming := Key{merge.AggregateNaming, "movie/Default"}
	tvNaming := Key{merge.AggregateNaming, "tv/Default"}
	media := Key{merge.AggregateMediaSettings, "movie/Default"}
	gone := Key{merge.AggregateMediaSettings, "tv/Default"}
	sizes := Key{merge.AggregateQualitySize, "movie/Sizes"}

	after[movieNaming]["colon_replacement_format"] = pv(t, `"delete"`)
	after[movieNaming]["movie_format"] = pv(t, `"{Movie Title} it's"`)
	after[tvNaming]["name"] = pv(t, `"tv/Shows"`)
	after[tvNaming]["colon_replacement_format"] = pv(t, `"custom"`)
	after[tvNaming]["custom_colon_replacement_format"] = pv(t, `" ~ "`)
	after[tvNaming]["multi_episode_style"] = pv(t, `"scene"`)
	names[ids[tvNaming]] = "tv/Shows"
	after[media]["propers_repacks"] = pv(t, `"PreferAndUpgrade"`)
	delete(after, gone)
	delete(names, ids[gone])
	after[sizes]["rows[Bluray-1080p]"] = pv(t, `{"max":200,"min":6,"preferred":100}`)
	delete(after[sizes], "rows[HDTV-720p]")
	after[sizes]["rows[WEBDL-2160p]"] = pv(t, `{"max":0,"min":10.5,"preferred":0}`)

	created := Key{merge.AggregateQualitySize, "tv/New"}
	createdID := int64(len(ids) + 1)
	names[createdID] = created.Name
	createdDoc := map[string]merge.Value{"name": pv(t, `"tv/New"`), "rows[SDTV]": pv(t, `{"max":10,"min":1,"preferred":5}`)}

	changes := []EmitChange{{Kind: created.Kind, After: createdDoc}, {Kind: gone.Kind, Before: before[gone]}}
	for _, k := range []Key{movieNaming, tvNaming, media, sizes} {
		changes = append(changes, EmitChange{Kind: k.Kind, Before: before[k], After: after[k]})
	}
	op, err := EmitOps("Presets", changes, func(id int64) (string, bool) { n, ok := names[id]; return n, ok }, EmitTarget{})
	if err != nil {
		t.Fatal(err)
	}
	tree := maps.Clone(p.Files)
	tree[NextOpPath(p.Files, "Presets")] = op
	replayed, err := PrepareSnapshot(ctx, Snapshot{Commit: "check", Files: tree}, "", nil, p.AppliedOps)
	if err != nil {
		t.Fatalf("%v\n%s", err, op)
	}
	want := map[int64]map[string]merge.Value{createdID: createdDoc}
	nameIDs := map[Key]int64{created: createdID}
	for k, id := range ids {
		if doc, ok := after[k]; ok {
			want[id] = doc
			nameIDs[Key{k.Kind, names[id]}] = id
		}
	}
	if err := VerifyReplay(replayed, nameIDs, want, map[int64]bool{createdID: true}); err != nil {
		t.Fatalf("%v\n%s", err, op)
	}

	_, err = EmitOps("x", []EmitChange{{Kind: merge.AggregateNaming, After: map[string]merge.Value{
		"name": pv(t, `"movie/X"`), "description": pv(t, `"no column"`)}}}, func(int64) (string, bool) { return "", false }, EmitTarget{})
	if !errors.Is(err, ErrNotPublishable) {
		t.Fatalf("description: %v", err)
	}
}
