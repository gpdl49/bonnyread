package pcd_test

import (
	"context"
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

const delayOps = `
INSERT INTO quality_profiles (name, upgrade_score_increment) VALUES ('HD', 1);
INSERT INTO quality_profile_qualities (quality_profile_name, quality_name, position, enabled, upgrade_until) VALUES ('HD', 'Bluray-1080p', 0, 1, 1);
INSERT INTO delay_profiles (name, preferred_protocol, usenet_delay, torrent_delay, bypass_if_highest_quality, bypass_if_above_custom_format_score) VALUES ('Patient', 'prefer_usenet', 10, 20, 0, 0);
INSERT INTO delay_profiles (name, preferred_protocol, usenet_delay, torrent_delay, bypass_if_highest_quality, bypass_if_above_custom_format_score) VALUES ('Quick', 'prefer_usenet', 1, 2, 0, 0);
`

const delayExtensionOps = `
INSERT INTO tags (name) VALUES ('anime');
INSERT INTO bx_quality_profile_delay_profiles VALUES ('HD', 'Patient');
INSERT INTO bx_delay_profile_tags VALUES ('Patient', 'anime');
INSERT INTO bx_delay_profile_slots VALUES ('Patient', 'hd');
INSERT INTO bx_delay_profile_seconds VALUES ('Patient', 90, NULL, 5);
`

type prepared struct {
	p     *pcd.Prepared
	ids   map[pcd.Key]int64
	names map[int64]string
	docs  map[pcd.Key]map[string]merge.Value
}

func prepareDelay(t *testing.T, manifest, ops string) prepared {
	t.Helper()
	db := pcdtest.NewRepo(t)
	commit := db.Commit("main", map[string]string{"pcd.json": manifest, "ops/0.base.sql": ops})
	p, err := pcd.Prepare(context.Background(), pcd.Remote{URL: db.URL()}, pcd.Target{Commit: commit}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := prepared{p: p, ids: map[pcd.Key]int64{}, names: map[int64]string{}, docs: map[pcd.Key]map[string]merge.Value{}}
	for i, d := range p.Docs {
		out.ids[pcd.Key{Kind: d.Kind, Name: d.Name}] = int64(i + 1)
		out.names[int64(i+1)] = d.Name
	}
	for _, d := range p.Docs {
		doc, problems, err := d.Encode(func(kind merge.Aggregate, name string) (int64, bool) {
			id, ok := out.ids[pcd.Key{Kind: kind, Name: name}]
			return id, ok
		})
		if err != nil || len(problems) > 0 {
			t.Fatal(problems, err)
		}
		out.docs[pcd.Key{Kind: d.Kind, Name: d.Name}] = doc
	}
	return out
}

func val(t *testing.T, s string) merge.Value {
	t.Helper()
	v, err := merge.ParseValue([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

var (
	hdKey      = pcd.Key{Kind: merge.AggregateQualityProfile, Name: "HD"}
	patientKey = pcd.Key{Kind: merge.AggregateDelayProfile, Name: "Patient"}
	quickKey   = pcd.Key{Kind: merge.AggregateDelayProfile, Name: "Quick"}
)

func TestDecodeExtensionDelaySettings(t *testing.T) {
	schema, extension := pcdtest.Schema(t), pcdtest.Extension(t)
	got := prepareDelay(t, pcdtest.ManifestWithExtension(schema, "1.1.0", extension, "^0.1.0"), delayOps+delayExtensionOps)
	if v := got.docs[hdKey]["delay_profile"].String(); v != strconv.FormatInt(got.ids[patientKey], 10) {
		t.Fatalf("delay_profile = %s", v)
	}
	delay := got.docs[patientKey]
	if delay["tags[anime]"].String() != "true" || delay["slots[hd]"].String() != "true" ||
		delay["delay_seconds"] != val(t, `{"ddl":5,"torrent":null,"usenet":90}`) {
		t.Fatalf("delay = %v", delay)
	}
	if !got.docs[quickKey]["delay_seconds"].IsAbsent() {
		t.Fatalf("quick = %v", got.docs[quickKey])
	}
	for _, notice := range got.p.Notices {
		if strings.Contains(notice, "bx_delay") || strings.Contains(notice, "bx_quality") {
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
	if problems := validate.Validate(database, got.ids[patientKey], merge.AggregateDelayProfile, delay); len(problems) > 0 {
		t.Fatal(problems)
	}
	bad := maps.Clone(delay)
	bad["delay_seconds"] = val(t, `{"ddl":-1,"torrent":null,"usenet":90}`)
	if len(validate.Validate(database, got.ids[patientKey], merge.AggregateDelayProfile, bad)) != 1 {
		t.Fatal("negative seconds were accepted")
	}
}

// publish emits the change from before to after and checks it by replay over
// before's tree (PRF-058, PRF-059).
func publishDelay(t *testing.T, before prepared, extension bool, changes []pcd.EmitChange, want map[pcd.Key]map[string]merge.Value, created ...int64) string {
	t.Helper()
	op, err := pcd.EmitOps("Delays", changes, func(id int64) (string, bool) {
		n, ok := before.names[id]
		return n, ok
	}, pcd.EmitTarget{Extension: extension})
	if err != nil {
		t.Fatal(err)
	}
	files := maps.Clone(before.p.Files)
	files[pcd.NextOpPath(files, "Delays")] = op
	replayed, err := pcd.PrepareSnapshot(context.Background(), pcd.Snapshot{Commit: "check", Files: files}, "", nil, nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, op)
	}
	ids, expected, isNew := map[pcd.Key]int64{}, map[int64]map[string]merge.Value{}, map[int64]bool{}
	for id, name := range before.names {
		for key := range want {
			if key.Name == name {
				ids[key], expected[id] = id, want[key]
			}
		}
	}
	for _, id := range created {
		isNew[id] = true
	}
	if err := pcd.VerifyReplay(replayed, ids, expected, isNew); err != nil {
		t.Fatalf("%v\n%s", err, op)
	}
	return string(op)
}

func TestEmitExtensionDelaySettings(t *testing.T) {
	schema, extension := pcdtest.Schema(t), pcdtest.Extension(t)
	manifest := pcdtest.ManifestWithExtension(schema, "1.1.0", extension, "^0.1.0")
	before := prepareDelay(t, manifest, delayOps+delayExtensionOps)
	quick := before.ids[quickKey]

	// Change the link, the tags, slots and seconds.
	after := maps.Clone(before.docs)
	hd := maps.Clone(after[hdKey])
	hd["delay_profile"] = val(t, strconv.FormatInt(quick, 10))
	slow := maps.Clone(after[patientKey])
	delete(slow, "tags[anime]")
	delete(slow, "slots[hd]")
	slow["slots[uhd]"] = val(t, "true")
	slow["delay_seconds"] = val(t, `{"ddl":0,"torrent":30,"usenet":null}`)
	fast := maps.Clone(after[quickKey])
	fast["tags[tv]"] = val(t, "true")
	fast["delay_seconds"] = val(t, `{"ddl":1,"torrent":2,"usenet":3}`)
	after[hdKey], after[patientKey], after[quickKey] = hd, slow, fast
	changes := []pcd.EmitChange{
		{Kind: hdKey.Kind, Before: before.docs[hdKey], After: hd},
		{Kind: patientKey.Kind, Before: before.docs[patientKey], After: slow},
		{Kind: quickKey.Kind, Before: before.docs[quickKey], After: fast},
	}
	if op := publishDelay(t, before, true, changes, after); !strings.Contains(op, "UPDATE bx_quality_profile_delay_profiles") {
		t.Fatalf("op =\n%s", op)
	}

	// Remove the link and the seconds; delete a delay profile with its rows.
	hd = maps.Clone(before.docs[hdKey])
	hd["delay_profile"] = val(t, "null")
	removed := map[pcd.Key]map[string]merge.Value{hdKey: hd, quickKey: before.docs[quickKey]}
	publishDelay(t, before, true, []pcd.EmitChange{
		{Kind: hdKey.Kind, Before: before.docs[hdKey], After: hd},
		{Kind: patientKey.Kind, Before: before.docs[patientKey]},
	}, removed)

	// Create everything on a database without any delay setting.
	empty := prepareDelay(t, manifest, delayOps)
	hd = maps.Clone(empty.docs[hdKey])
	hd["delay_profile"] = val(t, strconv.FormatInt(empty.ids[patientKey], 10))
	slow = maps.Clone(empty.docs[patientKey])
	slow["tags[anime]"], slow["slots[hd]"] = val(t, "true"), val(t, "true")
	slow["delay_seconds"] = val(t, `{"ddl":5,"torrent":null,"usenet":90}`)
	publishDelay(t, empty, true, []pcd.EmitChange{
		{Kind: hdKey.Kind, Before: empty.docs[hdKey], After: hd},
		{Kind: patientKey.Kind, Before: empty.docs[patientKey], After: slow},
	}, map[pcd.Key]map[string]merge.Value{hdKey: hd, patientKey: slow, quickKey: empty.docs[quickKey]})
}

// PRF-068: without the extension dependency no bx_ statement is written and
// delay settings are not publishable.
func TestEmitDelaySettingsWithoutExtension(t *testing.T) {
	schema := pcdtest.Schema(t)
	before := prepareDelay(t, pcdtest.Manifest(schema, "1.1.0"), delayOps)
	names := func(id int64) (string, bool) { n, ok := before.names[id]; return n, ok }
	for path, value := range map[string]string{"tags[anime]": "true", "slots[hd]": "true", "delay_seconds": `{"ddl":0,"torrent":1,"usenet":1}`} {
		after := maps.Clone(before.docs[patientKey])
		after[path] = val(t, value)
		for _, change := range []pcd.EmitChange{
			{Kind: patientKey.Kind, Before: before.docs[patientKey], After: after},
			{Kind: patientKey.Kind, After: after},
		} {
			if _, err := pcd.EmitOps("x", []pcd.EmitChange{change}, names, pcd.EmitTarget{}); !errors.Is(err, pcd.ErrNotPublishable) {
				t.Fatalf("%s: %v", path, err)
			}
			if !pcd.NeedsExtension([]pcd.EmitChange{change}) {
				t.Fatalf("%s does not need the extension", path)
			}
		}
	}
	// Deleting a delay profile of a plain database names no bx_ table.
	op, err := pcd.EmitOps("x", []pcd.EmitChange{{Kind: patientKey.Kind, Before: before.docs[patientKey]}}, names, pcd.EmitTarget{})
	if err != nil || strings.Contains(string(op), "bx_") {
		t.Fatalf("%v\n%s", err, op)
	}
}
