package validate

import (
	"errors"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
)

const (
	idRegex   = 1
	idCF      = 2
	idProfile = 3
	idDelay   = 4
	idOtherCF = 5
	idRegex2  = 6
)

func testDB(t *testing.T) *Database {
	t.Helper()
	db, err := NewDatabase([]Entity{
		{ID: idRegex, Kind: merge.AggregateRegex, Name: "HDR"},
		{ID: idRegex2, Kind: merge.AggregateRegex, Name: "DV"},
		{ID: idCF, Kind: merge.AggregateCustomFormat, Name: "HDR Formats"},
		{ID: idOtherCF, Kind: merge.AggregateCustomFormat, Name: "CRIT"},
		{ID: idProfile, Kind: merge.AggregateQualityProfile, Name: "WEB-1080p"},
		{ID: idDelay, Kind: merge.AggregateDelayProfile, Name: "Default"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func val(t *testing.T, raw string) merge.Value {
	t.Helper()
	v, err := merge.ParseValue([]byte(raw))
	if err != nil {
		t.Fatalf("parse %s: %v", raw, err)
	}
	return v
}

func doc(t *testing.T, raw map[string]string) map[string]merge.Value {
	t.Helper()
	out := make(map[string]merge.Value, len(raw))
	for k, v := range raw {
		out[k] = val(t, v)
	}
	return out
}

func with(base map[string]string, changes map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range changes {
		if v == "" {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return out
}

const goodItems = `[{"quality":"Bluray-2160p","enabled":false,"cutoff":false},` +
	`{"group":{"name":"WEB 1080p","members":["WEBDL-1080p","WEBRip-1080p"]},"enabled":true,"cutoff":true},` +
	`{"quality":"HDTV-1080p","enabled":true,"cutoff":false}]`

var goodProfile = map[string]string{
	"name":                    `"WEB-1080p"`,
	"upgrades_allowed":        `true`,
	"min_cf_score":            `0`,
	"upgrade_until_score":     `10000`,
	"upgrade_score_increment": `1`,
	"delay_profile":           `4`,
	"items":                   goodItems,
	"scores[2][*]":            `100`,
	"scores[5][movie]":        `-10000`,
}

var goodCF = map[string]string{
	"name":              `"HDR Formats"`,
	"include_in_rename": `false`,
	"conditions[HDR]":   `{"type":"release_title","domain":"*","negate":false,"required":true,"regex":1}`,
	"conditions[DV]":    `{"type":"release_title","domain":"movie","negate":false,"required":false,"regex":6}`,
	"conditions[Size]":  `{"type":"size","negate":false,"required":false,"regex":null}`,
}

var goodDelay = map[string]string{
	"name":          `"Default"`,
	"protocol":      `{"preferred_protocol":"prefer_usenet"}`,
	"usenet_delay":  `0`,
	"torrent_delay": `60`,
	"bypass":        `{"bypass_if_highest_quality":true,"bypass_if_above_custom_format_score":true,"minimum_custom_format_score":500}`,
}

func codes(problems []Problem) []string {
	out := make([]string, len(problems))
	for i, p := range problems {
		out[i] = string(p.Code) + "@" + p.Path
	}
	return out
}

func expect(t *testing.T, problems []Problem, want ...string) {
	t.Helper()
	got := codes(problems)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("problems = %v, want %v\n%v", got, want, problems)
	}
}

func TestValidAggregates(t *testing.T) {
	db := testDB(t)
	cases := []struct {
		name string
		self int64
		a    merge.Aggregate
		doc  map[string]string
	}{
		{"regex", idRegex, merge.AggregateRegex, map[string]string{"name": `"HDR"`, "pattern": `"\\bHDR(10)?\\b"`, "regex101_id": `null`}},
		{"regex with .NET named block", idRegex, merge.AggregateRegex, map[string]string{"name": `"HDR"`, "pattern": `"[\\p{IsCyrillic}]+"`}},
		{"lookbehind", idRegex, merge.AggregateRegex, map[string]string{"name": `"HDR"`, "pattern": `"(?<=^|[\\s.-])3L\\b"`}},
		{"custom format", idCF, merge.AggregateCustomFormat, goodCF},
		{"quality profile", idProfile, merge.AggregateQualityProfile, goodProfile},
		{"profile without delay", idProfile, merge.AggregateQualityProfile, with(goodProfile, map[string]string{"delay_profile": `null`})},
		{"delay profile", idDelay, merge.AggregateDelayProfile, goodDelay},
		{"only usenet", idDelay, merge.AggregateDelayProfile, with(goodDelay, map[string]string{
			"protocol": `{"preferred_protocol":"only_usenet"}`, "torrent_delay": "",
			"bypass": `{"bypass_if_highest_quality":false,"bypass_if_above_custom_format_score":false,"minimum_custom_format_score":null}`,
		})},
		{"autograb", 0, merge.AggregateAutograbRule, map[string]string{"name": `"race"`, "profile": `3`, "delay_profile": `4`, "priority": `1`}},
		{"new entity", 0, merge.AggregateRegex, map[string]string{"name": `"Atmos"`, "pattern": `"Atmos"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expect(t, Validate(db, tc.self, tc.a, doc(t, tc.doc)))
		})
	}
}

func TestNameUniqueness(t *testing.T) {
	db := testDB(t)
	regex := func(name string) map[string]merge.Value {
		return doc(t, map[string]string{"name": name, "pattern": `"x"`})
	}
	// Case variants collide within a kind (PRF-053), using full case folding.
	expect(t, Validate(db, 0, merge.AggregateRegex, regex(`"hdr"`)), "name_duplicate@name")
	expect(t, Validate(db, idRegex2, merge.AggregateRegex, regex(`"Hdr"`)), "name_duplicate@name")
	// Renaming an entity to its own name in another case is allowed.
	expect(t, Validate(db, idRegex, merge.AggregateRegex, regex(`"hDr"`)))
	// The same name is free in another kind.
	expect(t, Validate(db, 0, merge.AggregateRegex, regex(`"CRIT"`)))
	expect(t, Validate(db, 0, merge.AggregateRegex, regex(`"  "`)), "required@name")
	expect(t, Validate(db, 0, merge.AggregateRegex, doc(t, map[string]string{"pattern": `"x"`})), "required@name")

	folded, err := NewDatabase([]Entity{{ID: 1, Kind: merge.AggregateRegex, Name: "STRASSE"}})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, Validate(folded, 0, merge.AggregateRegex, regex(`"straße"`)), "name_duplicate@name")
}

func TestNewDatabaseRejectsBadIDs(t *testing.T) {
	if _, err := NewDatabase([]Entity{{ID: 1, Kind: merge.AggregateRegex}, {ID: 1, Kind: merge.AggregateRegex}}); err == nil {
		t.Fatal("duplicate id accepted")
	}
	if _, err := NewDatabase([]Entity{{Kind: merge.AggregateRegex}}); err == nil {
		t.Fatal("zero id accepted")
	}
	// Upstream name collisions are recorded on pull, not rejected (PRF-025).
	if _, err := NewDatabase([]Entity{{ID: 1, Kind: merge.AggregateRegex, Name: "A"}, {ID: 2, Kind: merge.AggregateRegex, Name: "a"}}); err != nil {
		t.Fatal(err)
	}
}

func TestReferences(t *testing.T) {
	db := testDB(t)
	cf := func(cond string) map[string]merge.Value {
		return doc(t, with(goodCF, map[string]string{"conditions[HDR]": cond}))
	}
	expect(t, Validate(db, idCF, merge.AggregateCustomFormat, cf(`{"type":"release_title","regex":99}`)), "reference_missing@conditions[HDR]")
	expect(t, Validate(db, idCF, merge.AggregateCustomFormat, cf(`{"type":"release_title","regex":2}`)), "reference_kind@conditions[HDR]")
	expect(t, Validate(db, idCF, merge.AggregateCustomFormat, cf(`{"type":"release_title","regex":"1"}`)), "value_type@conditions[HDR]")
	expect(t, Validate(db, idCF, merge.AggregateCustomFormat, cf(`{"type":"release_title","domain":"radarr","regex":1}`)), "domain@conditions[HDR]")
	expect(t, Validate(db, idCF, merge.AggregateCustomFormat, cf(`[1]`)), "value_type@conditions[HDR]")

	profile := func(changes map[string]string) map[string]merge.Value {
		return doc(t, with(goodProfile, changes))
	}
	expect(t, Validate(db, idProfile, merge.AggregateQualityProfile, profile(map[string]string{"scores[99][tv]": `5`})), "reference_missing@scores[99][tv]")
	expect(t, Validate(db, idProfile, merge.AggregateQualityProfile, profile(map[string]string{"scores[1][*]": `5`})), "reference_kind@scores[1][*]")
	expect(t, Validate(db, idProfile, merge.AggregateQualityProfile, profile(map[string]string{"delay_profile": `2`})), "reference_kind@delay_profile")
	expect(t, Validate(db, idProfile, merge.AggregateQualityProfile, profile(map[string]string{"delay_profile": `77`})), "reference_missing@delay_profile")

	// A reference into another database is a missing reference here (PRF-052).
	other, err := NewDatabase([]Entity{{ID: idProfile, Kind: merge.AggregateQualityProfile, Name: "WEB-1080p"}})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, Validate(other, idProfile, merge.AggregateQualityProfile, doc(t, goodProfile)),
		"reference_missing@delay_profile", "reference_missing@scores[2][*]", "reference_missing@scores[5][movie]")

	expect(t, Validate(db, 0, merge.AggregateAutograbRule, doc(t, map[string]string{"name": `"r"`, "profile": `4`, "delay_profile": `3`})),
		"reference_kind@delay_profile", "reference_kind@profile")
}

func TestRegexBoundsAndCompile(t *testing.T) {
	db := testDB(t)
	regex := func(pattern string) map[string]merge.Value {
		v, err := merge.ValueOf(pattern)
		if err != nil {
			t.Fatal(err)
		}
		return map[string]merge.Value{"name": val(t, `"HDR"`), "pattern": v}
	}
	expect(t, Validate(db, idRegex, merge.AggregateRegex, regex(`(unclosed`)), "pattern_compile@pattern")
	expect(t, Validate(db, idRegex, merge.AggregateRegex, regex(`\p{IsNoSuchBlock}`)), "pattern_compile@pattern")
	expect(t, Validate(db, idRegex, merge.AggregateRegex, regex("")), "required@pattern")
	expect(t, Validate(db, idRegex, merge.AggregateRegex, regex(strings.Repeat("a", MaxPatternBytes))))
	// Over the bound the pattern is rejected without compiling, even if valid.
	expect(t, Validate(db, idRegex, merge.AggregateRegex, regex(strings.Repeat("a", MaxPatternBytes+1))), "pattern_too_long@pattern")
	// The bound counts bytes, not runes.
	expect(t, Validate(db, idRegex, merge.AggregateRegex, regex(strings.Repeat("é", MaxPatternBytes/2+1))), "pattern_too_long@pattern")
	expect(t, Validate(db, idRegex, merge.AggregateRegex, map[string]merge.Value{"name": val(t, `"HDR"`), "pattern": val(t, `3`)}), "required@pattern")
}

func TestProfileChecks(t *testing.T) {
	db := testDB(t)
	profile := func(changes map[string]string) map[string]merge.Value {
		return doc(t, with(goodProfile, changes))
	}
	cases := []struct {
		name    string
		changes map[string]string
		want    []string
	}{
		{"zero increment", map[string]string{"upgrade_score_increment": `0`}, []string{"upgrade_score_increment@upgrade_score_increment"}},
		{"negative increment", map[string]string{"upgrade_score_increment": `-1`}, []string{"upgrade_score_increment@upgrade_score_increment"}},
		{"missing increment", map[string]string{"upgrade_score_increment": ""}, []string{"upgrade_score_increment@upgrade_score_increment"}},
		{"no cutoff", map[string]string{"items": `[{"quality":"A","enabled":true}]`}, []string{"cutoff@items"}},
		{"two cutoffs", map[string]string{"items": `[{"quality":"A","enabled":true,"cutoff":true},{"quality":"B","enabled":true,"cutoff":true}]`}, []string{"cutoff@items"}},
		{"disabled cutoff", map[string]string{"items": `[{"quality":"A","enabled":false,"cutoff":true},{"quality":"B","enabled":true}]`}, []string{"cutoff@items"}},
		{"nothing enabled", map[string]string{"items": `[{"quality":"A","enabled":false,"cutoff":false}]`}, []string{"cutoff@items", "items@items"}},
		{"quality and group", map[string]string{"items": `[{"quality":"A","group":{"name":"G","members":["B"]},"enabled":true,"cutoff":true}]`}, []string{"cutoff@items", "items@items", "items@items"}},
		{"duplicate quality across group", map[string]string{"items": `[{"quality":"A","enabled":true,"cutoff":true},{"group":{"name":"G","members":["A"]},"enabled":true}]`}, []string{"items@items"}},
		{"duplicate group", map[string]string{"items": `[{"group":{"name":"G","members":["A"]},"enabled":true,"cutoff":true},{"group":{"name":"g","members":["B"]},"enabled":true}]`}, []string{"items@items"}},
		{"empty group", map[string]string{"items": `[{"group":{"name":"G","members":[]},"enabled":true,"cutoff":true}]`}, []string{"items@items"}},
		{"empty quality", map[string]string{"items": `[{"quality":"","enabled":true,"cutoff":true}]`}, []string{"items@items"}},
		{"no items", map[string]string{"items": ""}, []string{"items@items"}},
		{"bad items", map[string]string{"items": `[1]`}, []string{"value_type@items"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expect(t, Validate(db, idProfile, merge.AggregateQualityProfile, profile(tc.changes)), tc.want...)
		})
	}
}

func TestDelayPairing(t *testing.T) {
	db := testDB(t)
	delay := func(changes map[string]string) map[string]merge.Value {
		return doc(t, with(goodDelay, changes))
	}
	cases := []struct {
		name    string
		changes map[string]string
		want    []string
	}{
		{"prefer without torrent delay", map[string]string{"torrent_delay": ""}, []string{"delay_protocol@protocol"}},
		{"only usenet with torrent delay", map[string]string{"protocol": `{"preferred_protocol":"only_usenet"}`}, []string{"delay_protocol@protocol"}},
		{"only torrent", map[string]string{"protocol": `{"preferred_protocol":"only_torrent"}`, "usenet_delay": ""}, nil},
		{"only torrent with usenet delay", map[string]string{"protocol": `{"preferred_protocol":"only_torrent"}`}, []string{"delay_protocol@protocol"}},
		{"unknown protocol", map[string]string{"protocol": `{"preferred_protocol":"ddl"}`}, []string{"delay_protocol@protocol"}},
		{"missing protocol", map[string]string{"protocol": ""}, []string{"required@protocol"}},
		{"negative delay", map[string]string{"usenet_delay": `-5`}, []string{"delay_protocol@usenet_delay"}},
		{"score bypass without minimum", map[string]string{"bypass": `{"bypass_if_highest_quality":true,"bypass_if_above_custom_format_score":true}`}, []string{"delay_bypass@bypass"}},
		{"minimum without score bypass", map[string]string{"bypass": `{"bypass_if_highest_quality":true,"bypass_if_above_custom_format_score":false,"minimum_custom_format_score":5}`}, []string{"delay_bypass@bypass"}},
		{"missing flag", map[string]string{"bypass": `{"bypass_if_above_custom_format_score":false}`}, []string{"delay_bypass@bypass"}},
		{"fractional minimum", map[string]string{"bypass": `{"bypass_if_highest_quality":true,"bypass_if_above_custom_format_score":true,"minimum_custom_format_score":1.5}`}, []string{"delay_bypass@bypass"}},
		{"no bypass object", map[string]string{"bypass": ""}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expect(t, Validate(db, idDelay, merge.AggregateDelayProfile, delay(tc.changes)), tc.want...)
		})
	}
}

func TestUnknownPathIsAProblem(t *testing.T) {
	expect(t, Validate(testDB(t), idRegex, merge.AggregateRegex, doc(t, map[string]string{"name": `"HDR"`, "pattern": `"x"`, "items": `[]`})), "value_type@items")
}

func TestCheckWriteRejectsOnlyIntroducedProblems(t *testing.T) {
	db := testDB(t)
	// Upstream already has two cutoffs (recorded on pull, PRF-025).
	broken := with(goodProfile, map[string]string{"items": `[{"quality":"A","enabled":true,"cutoff":true},{"quality":"B","enabled":true,"cutoff":true}]`})
	current := doc(t, broken)
	if err := CheckWrite(db, idProfile, merge.AggregateQualityProfile, current, doc(t, with(broken, map[string]string{"min_cf_score": `10`}))); err != nil {
		t.Fatalf("unrelated edit rejected: %v", err)
	}
	err := CheckWrite(db, idProfile, merge.AggregateQualityProfile, current, doc(t, with(broken, map[string]string{"scores[42][*]": `1`})))
	var verr *Error
	if !errors.As(err, &verr) || !errors.Is(err, ErrInvalidAggregate) {
		t.Fatalf("err = %v, want *Error", err)
	}
	expect(t, verr.Problems, "reference_missing@scores[42][*]")
	// A new entity has no current state: every problem counts.
	err = CheckWrite(db, 0, merge.AggregateQualityProfile, nil, doc(t, broken))
	if !errors.As(err, &verr) {
		t.Fatalf("err = %v", err)
	}
	expect(t, verr.Problems, "cutoff@items", "name_duplicate@name")
}
