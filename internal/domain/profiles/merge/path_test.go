package merge

import (
	"errors"
	"slices"
	"testing"
)

var aggregates = []Aggregate{
	AggregateRegex, AggregateCustomFormat, AggregateQualityProfile, AggregateDelayProfile, AggregateNaming,
	AggregateMediaSettings, AggregateQualitySize, AggregateTestEntity, AggregateAutograbRule,
}

func TestParsePath(t *testing.T) {
	tests := []struct {
		aggregate Aggregate
		text      string
		want      Path
	}{
		{AggregateRegex, "pattern", Path{Field: "pattern"}},
		{AggregateNaming, "name", Path{Field: "name"}},
		{AggregateTestEntity, "tags[hd]", Path{Field: "tags", Key: "hd"}},
		{AggregateQualityProfile, "scores[7][*]", ScorePath(7, DomainAny)},
		{AggregateQualityProfile, "scores[7][audiobook]", ScorePath(7, DomainAudiobook)},
		{AggregateQualitySize, "rows[Bluray-1080p]", Path{Field: "rows", Key: "Bluray-1080p"}},
		{AggregateAutograbRule, "limits[daily]", Path{Field: "limits", Key: "daily"}},
		// Keys that contain the path's own punctuation.
		{AggregateCustomFormat, "conditions[a]b]", Path{Field: "conditions", Key: "a]b"}},
		{AggregateCustomFormat, "conditions[x][y]", Path{Field: "conditions", Key: "x][y"}},
		{AggregateCustomFormat, "conditions[a|movie]", Path{Field: "conditions", Key: "a|movie"}},
		{AggregateCustomFormat, "conditions[ HDR ]", Path{Field: "conditions", Key: " HDR "}},
		{AggregateCustomFormat, "tests[[Group] Show - 01|tv]", Path{Field: "tests", Key: "[Group] Show - 01", Domain: DomainTV}},
		{AggregateCustomFormat, "tests[A|movie|tv]", Path{Field: "tests", Key: "A|movie", Domain: DomainTV}},
	}
	for _, tt := range tests {
		got, err := ParsePath(tt.aggregate, tt.text)
		if err != nil || got != tt.want {
			t.Errorf("ParsePath(%s, %q) = %+v, %v, want %+v", tt.aggregate, tt.text, got, err, tt.want)
		}
		if got := tt.want.String(); got != tt.text {
			t.Errorf("%+v.String() = %q, want %q", tt.want, got, tt.text)
		}
	}
}

func TestParsePathRejects(t *testing.T) {
	tests := map[Aggregate][]string{
		AggregateQualityProfile: {
			"", "[", "[x]", "Name", " name", "name ", "pattern", "name[x]", "name[", "items[0]", "create[x]",
			"tags", "tags[", "tags[]", "tags]", "tags[a", "tags[a]x", "tags[a\x00]", "tags[\xff]",
			"scores", "scores[7]", "scores[7][]", "scores[][*]", "scores[7][*", "scores[7][series]", "scores[7][Movie]",
			"scores[7|movie]", "scores[07][*]", "scores[+7][*]", "scores[0][*]", "scores[-7][*]", "scores[x][*]",
			"scores[7][8][*]", "scores[9223372036854775808][*]",
		},
		AggregateCustomFormat: {
			"conditions[]", "tests[title]", "tests[title|]", "tests[|movie]", "tests[title|*]", "tests[title|radarr]",
			"tests[title][movie]", "tests[title|movie ]", "scores[7][*]",
		},
		AggregateNaming: {"rows[SDTV]", "movie_format[x]"},
		"profile":       {"name"},
	}
	for aggregate, texts := range tests {
		for _, text := range texts {
			if got, err := ParsePath(aggregate, text); !errors.Is(err, ErrInvalidPatch) || got != (Path{}) {
				t.Errorf("ParsePath(%s, %q) = %+v, %v", aggregate, text, got, err)
			}
		}
	}
}

func TestCheckPathRejectsMisplacedParts(t *testing.T) {
	for _, path := range []Path{
		{Field: "name", Domain: DomainMovie},
		{Field: "conditions", Key: "HDR", Domain: DomainMovie},
		{Field: "tests", Key: "title"},
	} {
		if err := AggregateCustomFormat.CheckPath(path); !errors.Is(err, ErrInvalidPatch) {
			t.Errorf("%+v: %v", path, err)
		}
	}
	if err := AggregateQualityProfile.CheckPath(ScorePath(0, DomainAny)); !errors.Is(err, ErrInvalidPatch) {
		t.Errorf("score of entity 0: %v", err)
	}
}

// Fields pins the path table of PRF-033.
func TestFields(t *testing.T) {
	own := map[Aggregate][]string{
		AggregateRegex:          {"pattern", "regex101_id"},
		AggregateCustomFormat:   {"include_in_rename", "conditions", "tests"},
		AggregateQualityProfile: {"upgrades_allowed", "min_cf_score", "upgrade_until_score", "upgrade_score_increment", "language", "delay_profile", "items", "scores"},
		AggregateDelayProfile:   {"protocol", "usenet_delay", "torrent_delay", "bypass", "slots", "delay_seconds"},
		AggregateQualitySize:    {"rows"},
		AggregateNaming: {"rename", "replace_illegal_characters", "colon_replacement_format", "custom_colon_replacement_format",
			"movie_format", "movie_folder_format", "standard_episode_format", "daily_episode_format", "anime_episode_format",
			"series_folder_format", "season_folder_format", "multi_episode_style"},
		AggregateMediaSettings: {"propers_repacks", "enable_media_info"},
		AggregateAutograbRule:  {"scope", "profile", "identity", "upgrade", "delay_profile", "priority", "action_ref", "conditions", "limits"},
	}
	for _, aggregate := range aggregates {
		want := slices.Sorted(slices.Values(append([]string{"name", "description", "tags", "create", "delete"}, own[aggregate]...)))
		if got := aggregate.Fields(); !slices.Equal(got, want) {
			t.Errorf("%s fields = %v, want %v", aggregate, got, want)
		}
	}
	if Aggregate("profile").Fields() != nil {
		t.Error("an unknown aggregate has fields")
	}
}

func TestValidatePatch(t *testing.T) {
	const (
		qp = AggregateQualityProfile
		cf = AggregateCustomFormat
		dp = AggregateDelayProfile
		ag = AggregateAutograbRule
	)
	tests := []struct {
		aggregate         Aggregate
		op                Op
		path, base, value string
		ok                bool
	}{
		{qp, OpSet, "name", `"a"`, `"b"`, true},
		{qp, OpSet, "name", `"a"`, `1`, false},
		{qp, OpSet, "name", `"a"`, `null`, false},
		{qp, OpAdd, "name", ``, `"b"`, false},
		{qp, OpRemove, "name", `"a"`, ``, false},
		{qp, OpSet, "name", `"a"`, ``, false},
		{qp, OpSet, "upgrades_allowed", `true`, `false`, true},
		{qp, OpSet, "upgrades_allowed", `true`, `0`, false},
		{qp, OpSet, "min_cf_score", `0`, `-10`, true},
		{qp, OpSet, "min_cf_score", `0`, `1.5`, false},
		{qp, OpSet, "min_cf_score", `0`, `"1"`, false},
		{qp, OpSet, "min_cf_score", `0`, `9223372036854775808`, false},
		{qp, OpSet, "language", `"en"`, `null`, true},
		{qp, OpSet, "delay_profile", `null`, `4`, true},
		{qp, OpSet, "delay_profile", `null`, `0`, false},
		{qp, OpSet, "delay_profile", `null`, `"Slow"`, false},
		{qp, OpSet, "items", `[]`, `[{"name":"A"}]`, true},
		{qp, OpSet, "items", `[]`, `{}`, false},
		{qp, OpAdd, "scores[7][movie]", ``, `0`, true},
		{qp, OpSet, "scores[7][*]", `1`, `2`, true},
		{qp, OpRemove, "scores[7][*]", `1`, ``, true},
		{qp, OpRemove, "scores[7][*]", `1`, `2`, false},
		{qp, OpSet, "scores[7][*]", `1`, `null`, false},
		{qp, OpAdd, "tags[hd]", ``, `true`, true},
		{qp, OpRemove, "tags[hd]", `true`, ``, true},
		{qp, OpSet, "tags[hd]", ``, `true`, false},
		{qp, OpAdd, "tags[hd]", ``, `"hd"`, false},
		{qp, OpAdd, "tags[hd]", `false`, `true`, false},
		{cf, OpAdd, "conditions[HDR]", ``, `{"type":"release_title"}`, true},
		{cf, OpSet, "conditions[HDR]", `{}`, `"x"`, false},
		{cf, OpAdd, "tests[A|movie]", ``, `{"should_match":true}`, true},
		{dp, OpSet, "protocol", `{}`, `{"preferred":"usenet"}`, true},
		{dp, OpSet, "protocol", `{}`, `"usenet"`, false},
		{ag, OpSet, "action_ref", `null`, `3`, true},
		{ag, OpAdd, "limits[daily]", ``, `5`, true},
		{ag, OpAdd, "limits[daily]", ``, `null`, false},
		{AggregateQualitySize, OpSet, "rows[SDTV]", `{}`, `{"min":0.5}`, true},
		{qp, OpCreate, "create", ``, `{"name":"A"}`, true},
		{qp, OpCreate, "create", ``, `[]`, false},
		{qp, OpCreate, "create", `{}`, `{"name":"A"}`, false},
		{qp, OpCreate, "delete", ``, `{}`, false},
		{qp, OpSet, "create", ``, `{}`, false},
		{qp, OpCreate, "name", ``, `"a"`, false},
		{qp, OpDelete, "delete", `{"name":"A"}`, ``, true},
		{qp, OpDelete, "delete", ``, `{}`, false},
		{qp, "replace", "name", ``, `"a"`, false},
	}
	for _, tt := range tests {
		err := ValidatePatch(tt.aggregate, patch(t, LayerLocal, tt.op, tt.path, tt.base, tt.value))
		if tt.ok && err != nil || !tt.ok && !errors.Is(err, ErrInvalidPatch) {
			t.Errorf("%s %s %s %s→%s: %v, want ok=%v", tt.aggregate, tt.op, tt.path, tt.base, tt.value, err, tt.ok)
		}
	}
	// PRF-070: the action binding is never published.
	if err := ValidatePatch(ag, patch(t, LayerDraft, OpSet, "action_ref", "null", "3")); !errors.Is(err, ErrInvalidPatch) {
		t.Errorf("draft action_ref: %v", err)
	}
	for _, change := range []func(*Patch){
		func(p *Patch) { p.Layer = "upstream" },
		func(p *Patch) { p.State = "" },
		func(p *Patch) { p.Path = "" },
	} {
		p := patch(t, LayerLocal, OpSet, "name", `"a"`, `"b"`)
		change(&p)
		if err := ValidatePatch(qp, p); !errors.Is(err, ErrInvalidPatch) {
			t.Errorf("%+v: %v", p, err)
		}
	}
}

// Every accepted text is canonical, so two texts never name one path.
func FuzzParsePath(f *testing.F) {
	for _, text := range []string{"name", "tags[a]", "conditions[a]b]", "tests[a|b|tv]", "scores[7][*]", "scores[7][8][*]", "tests[|][|movie]", "x[", "]"} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		for _, aggregate := range aggregates {
			path, err := ParsePath(aggregate, text)
			if err == nil && path.String() != text {
				t.Errorf("%s: %q parsed as %+v, which prints %q", aggregate, text, path, path)
			}
		}
	})
}

// Every valid path reads back as itself, so two paths never share one text.
func FuzzPathText(f *testing.F) {
	for _, key := range []string{"a", "a]b", "a|movie", "x][*", "[", "]", "|"} {
		f.Add(key)
	}
	f.Fuzz(func(t *testing.T, key string) {
		for _, path := range []Path{
			{Field: "tags", Key: key}, {Field: "conditions", Key: key}, {Field: "tests", Key: key, Domain: DomainMovie},
		} {
			if AggregateCustomFormat.CheckPath(path) != nil {
				continue
			}
			if got, err := ParsePath(AggregateCustomFormat, path.String()); err != nil || got != path {
				t.Errorf("%+v reads back as %+v, %v", path, got, err)
			}
		}
	})
}
