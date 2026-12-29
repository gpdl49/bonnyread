package pcd

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
)

func pv(t *testing.T, s string) merge.Value {
	t.Helper()
	v, err := merge.ParseValue([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// encodeAll encodes every prepared doc with resolve.
func encodeAll(t *testing.T, p *Prepared, resolve Resolver) map[Key]map[string]merge.Value {
	t.Helper()
	out := map[Key]map[string]merge.Value{}
	for _, d := range p.Docs {
		doc, _, err := d.Encode(resolve)
		if err != nil {
			t.Fatal(err)
		}
		out[Key{d.Kind, d.Name}] = doc
	}
	return out
}

// PRF-058/PRF-059: an emitted op replays on the tree it was built for and
// yields exactly the intended docs; untouched docs are unchanged.
func TestEmitOpsRoundTrip(t *testing.T) {
	ctx := context.Background()
	schema := schemaRepo(t)
	db := newRepo(t)
	db.commit("v2", map[string]string{"pcd.json": manifestFor(schema, "^1.0"), "ops/0.base.sql": baseOps})
	p, err := Prepare(ctx, Remote{URL: db.url()}, Target{Branch: "v2"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[Key]int64{}
	names := map[int64]string{}
	next := int64(1)
	for _, d := range p.Docs {
		ids[Key{d.Kind, d.Name}] = next
		names[next] = d.Name
		next++
	}
	before := encodeAll(t, p, func(kind merge.Aggregate, name string) (int64, bool) {
		id, ok := ids[Key{kind, name}]
		return id, ok
	})
	after := map[Key]map[string]merge.Value{}
	for k, doc := range before {
		after[k] = maps.Clone(doc)
	}
	key := func(kind merge.Aggregate, name string) Key { return Key{kind, name} }
	regex, cf := key(merge.AggregateRegex, "x265"), key(merge.AggregateCustomFormat, "x265 (HD)")
	profile, delay := key(merge.AggregateQualityProfile, "1080p"), key(merge.AggregateDelayProfile, "Default")
	regexID, cfID := ids[regex], ids[cf]

	// Rename and edit the regex; the condition referencing it keeps its id.
	after[regex]["name"] = pv(t, `"HEVC"`)
	after[regex]["pattern"] = pv(t, `"\\b(x265|HEVC|H\\.265)\\b"`)
	names[regexID] = "HEVC"
	// Edit the custom format: a scalar, a changed and a removed condition,
	// and a new test.
	after[cf]["description"] = pv(t, `"HEVC, any HD"`)
	after[cf]["conditions[Not 2160p]"] = pv(t, `{"domain":"movie","negate":false,"required":true,"type":"resolution","value":"2160p"}`)
	delete(after[cf], "conditions[French]")
	after[cf]["tests[Show.S01E01.720p.HEVC-GRP|tv]"] = pv(t, `{"should_match":true}`)
	// Create a regex and a custom format referencing it.
	av1Regex, av1CF := next, next+1
	names[av1Regex], names[av1CF] = "AV1", "AV1"
	created := []EmitChange{
		{Kind: merge.AggregateRegex, After: map[string]merge.Value{"name": pv(t, `"AV1"`), "pattern": pv(t, `"\\bAV1\\b"`), "tags[Streaming]": pv(t, "true")}},
		{Kind: merge.AggregateCustomFormat, After: map[string]merge.Value{
			"name": pv(t, `"AV1"`), "include_in_rename": pv(t, "true"),
			"conditions[AV1]": pv(t, `{"domain":"*","negate":false,"regex":`+itoa(av1Regex)+`,"required":true,"type":"release_title"}`),
		}},
	}
	// Edit the profile: scores, items, a scalar and a tag.
	after[profile]["scores["+itoa(cfID)+"][*]"] = pv(t, "-500")
	delete(after[profile], "scores["+itoa(cfID)+"][tv]")
	after[profile]["scores["+itoa(av1CF)+"][*]"] = pv(t, "25")
	after[profile]["upgrade_until_score"] = pv(t, "2000")
	after[profile]["items"] = pv(t, `[{"cutoff":false,"enabled":true,"quality":"Bluray-1080p"},{"cutoff":true,"enabled":true,"group":{"members":["WEBDL-1080p","WEBRip-1080p"],"name":"WEB 1080p"}}]`)
	delete(after[profile], "tags[Streaming]")
	after[delay]["torrent_delay"] = pv(t, "120")
	// Delete the broken regex.
	broken := key(merge.AggregateRegex, "Broken")
	delete(after, broken)

	changes := append([]EmitChange{}, created...)
	for _, k := range []Key{regex, cf, profile, delay} {
		changes = append(changes, EmitChange{Kind: k.Kind, Before: before[k], After: after[k]})
	}
	changes = append(changes, EmitChange{Kind: broken.Kind, Before: before[broken]})
	op, err := EmitOps("Round trip", changes, func(id int64) (string, bool) {
		n, ok := names[id]
		return n, ok
	}, EmitTarget{})
	if err != nil {
		t.Fatal(err)
	}
	text := string(op)
	if !strings.HasPrefix(text, "-- @operation: export\n") || !strings.Contains(text, "UPDATE regular_expressions SET name = 'HEVC' WHERE name = 'x265'") {
		t.Fatalf("op =\n%s", text)
	}
	files := map[string][]byte{}
	for name, content := range p.Files {
		files[name] = content
	}
	path := NextOpPath(files, "Round trip")
	if path != "ops/1.round-trip.sql" {
		t.Fatalf("path = %s", path)
	}
	files[path] = op
	files2 := map[string]string{}
	for name, content := range files {
		files2[name] = string(content)
	}
	c2 := db.commit("v2", files2)
	p2, err := Prepare(ctx, Remote{URL: db.url()}, Target{Commit: c2}, nil, p.AppliedOps)
	if err != nil {
		t.Fatalf("replay: %v\n%s", err, text)
	}
	resolve := func(kind merge.Aggregate, name string) (int64, bool) {
		for id, n := range names {
			if n != name {
				continue
			}
			switch {
			case id == av1Regex && kind == merge.AggregateRegex, id == av1CF && kind == merge.AggregateCustomFormat:
				return id, true
			case id < av1Regex:
				for k, kid := range ids {
					if kid == id && k.Kind == kind {
						return id, true
					}
				}
			}
		}
		return 0, false
	}
	got := encodeAll(t, p2, resolve)
	want := map[Key]map[string]merge.Value{}
	for k, doc := range after {
		want[Key{k.Kind, docText(doc, nil, "name")}] = doc
	}
	want[key(merge.AggregateRegex, "AV1")] = created[0].After
	want[key(merge.AggregateCustomFormat, "AV1")] = created[1].After
	for k, doc := range want {
		g, ok := got[k]
		if !ok {
			t.Errorf("%s %q missing after replay", k.Kind, k.Name)
			continue
		}
		for _, f := range unionKeys(doc, g) {
			if doc[f] != g[f] {
				// Defaults the decoder fills in for a created entity are fine.
				if _, isCreated := map[Key]bool{key(merge.AggregateRegex, "AV1"): true, key(merge.AggregateCustomFormat, "AV1"): true}[k]; isCreated && doc[f].IsAbsent() {
					continue
				}
				t.Errorf("%s %q %s = %s, want %s", k.Kind, k.Name, f, g[f], doc[f])
			}
		}
	}
	if len(got) != len(want) {
		t.Errorf("replay has %d docs, want %d", len(got), len(want))
	}
	if t.Failed() {
		t.Logf("op =\n%s", text)
	}
}

func TestEmitRejectsExtensionOnlyValues(t *testing.T) {
	_, err := EmitOps("x", []EmitChange{{Kind: merge.AggregateQualityProfile, After: map[string]merge.Value{
		"name": pv(t, `"P"`), "delay_profile": pv(t, "3"),
	}}}, func(int64) (string, bool) { return "D", true }, EmitTarget{})
	if !errors.Is(err, ErrNotPublishable) {
		t.Fatalf("err = %v", err)
	}
}

func TestNextOpPath(t *testing.T) {
	files := map[string][]byte{"ops/0.base.sql": nil, "ops/12.later.sql": nil, "README.md": nil, "ops/notes.txt": nil}
	if got := NextOpPath(files, "Tweak HD scores!"); got != "ops/13.tweak-hd-scores.sql" {
		t.Fatalf("path = %s", got)
	}
	if got := NextOpPath(nil, ""); !strings.HasPrefix(got, "ops/0.") {
		t.Fatalf("empty path = %s", got)
	}
}
