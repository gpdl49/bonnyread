package pcd_test

import (
	"errors"
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcd/pcdtest"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/validate"
)

const announceOps = `
INSERT INTO regular_expressions (name, pattern) VALUES ('Crew', '^crew$');
INSERT INTO custom_formats (name) VALUES ('Announce');
`

// One condition per type of PRF-069's announce row, written by hand.
const announceConditionOps = `
INSERT INTO custom_format_conditions (custom_format_name, name, type, arr_type, negate, required) VALUES
 ('Announce', 'uploader', 'uploader', 'all', 0, 1),
 ('Announce', 'freeleech_percent', 'freeleech_percent', 'all', 0, 0),
 ('Announce', 'seeders', 'seeders', 'all', 0, 0),
 ('Announce', 'leechers', 'leechers', 'all', 0, 0),
 ('Announce', 'age', 'age', 'all', 0, 0),
 ('Announce', 'announce_type', 'announce_type', 'all', 0, 0),
 ('Announce', 'origin', 'origin', 'all', 0, 0),
 ('Announce', 'protocol', 'protocol', 'all', 0, 0),
 ('Announce', 'indexer', 'indexer', 'all', 0, 0),
 ('Announce', 'category', 'category', 'all', 0, 0),
 ('Announce', 'tracker_tags', 'tracker_tags', 'all', 0, 0),
 ('Announce', 'scene', 'scene', 'all', 1, 0);
INSERT INTO bx_condition_patterns VALUES ('Announce', 'uploader', 'Crew');
INSERT INTO bx_condition_ranges VALUES ('Announce', 'freeleech_percent', 50, 100), ('Announce', 'seeders', 5, NULL),
 ('Announce', 'leechers', NULL, 9), ('Announce', 'age', 0, 60);
INSERT INTO bx_condition_values VALUES ('Announce', 'announce_type', 'promo'), ('Announce', 'announce_type', 'new'),
 ('Announce', 'origin', 'p2p'), ('Announce', 'protocol', 'torrent'),
 ('Announce', 'indexer', 'tag:private'), ('Announce', 'indexer', 'definition:example'),
 ('Announce', 'category', 'Movies/HD (x264)'), ('Announce', 'tracker_tags', 'o''brien');
`

var announceKey = pcd.Key{Kind: merge.AggregateCustomFormat, Name: "Announce"}

var announceShapes = map[string]string{
	"freeleech_percent": `"min":50,"max":100`,
	"seeders":           `"min":5`,
	"leechers":          `"max":9`,
	"age":               `"min":0,"max":60`,
	"announce_type":     `"values":["new","promo"]`,
	"origin":            `"values":["p2p"]`,
	"protocol":          `"values":["torrent"]`,
	"indexer":           `"values":["definition:example","tag:private"]`,
	"category":          `"values":["Movies/HD (x264)"]`,
	"tracker_tags":      `"values":["o'brien"]`,
	"scene":             ``,
}

func announceCondition(t *testing.T, typ, params string, negate, required bool) merge.Value {
	t.Helper()
	if params != "" {
		params = "," + params
	}
	return val(t, `{"type":"`+typ+`","domain":"*","negate":`+strconv.FormatBool(negate)+`,"required":`+strconv.FormatBool(required)+params+`}`)
}

func TestDecodeExtensionAnnounceConditions(t *testing.T) {
	schema, extension := pcdtest.Schema(t), pcdtest.Extension(t)
	got := prepareDelay(t, pcdtest.ManifestWithExtension(schema, "1.1.0", extension, "^0.1.0"), announceOps+announceConditionOps)
	doc := got.docs[announceKey]
	uploader := `"regex":` + strconv.FormatInt(got.ids[pcd.Key{Kind: merge.AggregateRegex, Name: "Crew"}], 10)
	if v := doc["conditions[uploader]"]; v != announceCondition(t, "uploader", uploader, false, true) {
		t.Fatalf("uploader = %s", v)
	}
	for typ, params := range announceShapes {
		if v := doc["conditions["+typ+"]"]; v != announceCondition(t, typ, params, typ == "scene", false) {
			t.Fatalf("%s = %s", typ, v)
		}
	}
	for _, notice := range got.p.Notices {
		if strings.Contains(notice, "bx_condition") {
			t.Fatalf("notice = %s", notice)
		}
	}
	entities := []validate.Entity{}
	for key, id := range got.ids {
		entities = append(entities, validate.Entity{ID: id, Kind: key.Kind, Name: key.Name})
	}
	database, err := validate.NewDatabase(entities)
	if err != nil {
		t.Fatal(err)
	}
	if problems := validate.Validate(database, got.ids[announceKey], merge.AggregateCustomFormat, doc); len(problems) > 0 {
		t.Fatal(problems)
	}
	for _, bad := range []merge.Value{
		announceCondition(t, "freeleech_percent", `"max":101`, false, false),
		announceCondition(t, "seeders", ``, false, false),
		announceCondition(t, "age", `"min":2,"max":1`, false, false),
		announceCondition(t, "origin", `"values":["web"]`, false, false),
		announceCondition(t, "indexer", `"values":["7"]`, false, false),
		announceCondition(t, "category", `"values":["b","a"]`, false, false),
		announceCondition(t, "tracker_tags", `"values":[]`, false, false),
	} {
		changed := maps.Clone(doc)
		changed["conditions[bad]"] = bad
		if problems := validate.Validate(database, got.ids[announceKey], merge.AggregateCustomFormat, changed); len(problems) != 1 {
			t.Fatalf("%s: %v", bad, problems)
		}
	}
}

func TestEmitExtensionAnnounceConditions(t *testing.T) {
	schema, extension := pcdtest.Schema(t), pcdtest.Extension(t)
	manifest := pcdtest.ManifestWithExtension(schema, "1.1.0", extension, "^0.1.0")
	before := prepareDelay(t, manifest, announceOps+announceConditionOps)
	doc := before.docs[announceKey]
	regexKey := pcd.Key{Kind: merge.AggregateRegex, Name: "Crew"}

	// Create every type on a format without conditions.
	empty := prepareDelay(t, manifest, announceOps)
	created := maps.Clone(empty.docs[announceKey])
	for path, v := range doc {
		if strings.HasPrefix(path, "conditions[") {
			created[path] = v
		}
	}
	created["conditions[uploader]"] = announceCondition(t, "uploader",
		`"regex":`+strconv.FormatInt(empty.ids[regexKey], 10), false, true)
	change := pcd.EmitChange{Kind: announceKey.Kind, Before: empty.docs[announceKey], After: created}
	if !pcd.NeedsExtension([]pcd.EmitChange{change}) {
		t.Fatal("announce conditions do not need the extension")
	}
	op := publishDelay(t, empty, true, []pcd.EmitChange{change},
		map[pcd.Key]map[string]merge.Value{announceKey: created, regexKey: empty.docs[regexKey]})
	for _, table := range []string{"bx_condition_patterns", "bx_condition_ranges", "bx_condition_values"} {
		if !strings.Contains(op, "INSERT INTO "+table) {
			t.Fatalf("no %s in\n%s", table, op)
		}
	}

	// Change and remove conditions, under a renamed format.
	after := maps.Clone(doc)
	after["name"] = val(t, `"Renamed"`)
	after["conditions[seeders]"] = announceCondition(t, "seeders", `"max":3`, false, false)
	after["conditions[category]"] = announceCondition(t, "category", `"values":["a","b"]`, false, false)
	delete(after, "conditions[origin]")
	delete(after, "conditions[uploader]")
	renamed := pcd.Key{Kind: announceKey.Kind, Name: "Renamed"}
	before.names[before.ids[announceKey]] = "Renamed"
	publishDelay(t, before, true, []pcd.EmitChange{{Kind: announceKey.Kind, Before: doc, After: after}},
		map[pcd.Key]map[string]merge.Value{renamed: after, regexKey: before.docs[regexKey]})
	before.names[before.ids[announceKey]] = "Announce"

	// Delete the format with its rows.
	publishDelay(t, before, true, []pcd.EmitChange{{Kind: announceKey.Kind, Before: doc}},
		map[pcd.Key]map[string]merge.Value{regexKey: before.docs[regexKey]})

	// PRF-071: without the extension dependency they are not publishable.
	plain := prepareDelay(t, pcdtest.Manifest(schema, "1.1.0"), announceOps)
	names := func(id int64) (string, bool) { n, ok := plain.names[id]; return n, ok }
	for path, v := range doc {
		if !strings.HasPrefix(path, "conditions[") || path == "conditions[uploader]" {
			continue
		}
		with := maps.Clone(plain.docs[announceKey])
		with[path] = v
		_, err := pcd.EmitOps("x", []pcd.EmitChange{{Kind: announceKey.Kind, Before: plain.docs[announceKey], After: with}}, names, pcd.EmitTarget{})
		if !errors.Is(err, pcd.ErrNotPublishable) || !strings.Contains(err.Error(), "needs the extension schema") {
			t.Fatalf("%s: %v", path, err)
		}
	}
}
