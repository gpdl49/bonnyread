package cond

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

func ptr(v float64) *float64 { return &v }

// baseFacts is an invented movie release with every fact known.
func baseFacts() *Facts {
	return &Facts{
		Title:            "Lantern.Harbor.2021.Directors.Cut.2160p.UHD.BluRay.REMUX.HDR.DV.TrueHD.Atmos.7.1.HEVC-QUAYSIDE",
		ReleaseGroup:     Is("QUAYSIDE"),
		Editions:         Is([]string{"Directors Cut"}),
		ParsedTitle:      Is("Lantern Harbor"),
		Description:      Is("an invented description"),
		Uploader:         Is("harbormaster"),
		Category:         Is("Movies/UHD"),
		RecordLabel:      Is(""),
		TrackerTags:      Is([]string{"remux", "hdr"}),
		Source:           Is("bluray"),
		Resolution:       Is("2160p"),
		QualityModifier:  Is("remux"),
		ReleaseType:      Is(""),
		Codec:            Is("h265"),
		HDR:              Is([]string{"hdr10", "dolby_vision"}),
		Audio:            Is([]string{"truehd", "atmos"}),
		Container:        Is("mkv"),
		AnnounceType:     Is("new"),
		Origin:           Is("internal"),
		Media:            Is(""),
		AudioFormat:      Is(""),
		BitDepth:         Is("10"),
		Quality:          Is("remux-2160p"),
		Protocol:         Is("torrent"),
		Languages:        Is([]string{"en", "fr"}),
		OriginalLanguage: Is("fr"),
		IndexerFlags:     Is(IndexerFlags{Set: []string{"internal", "scene"}, DownloadFactor: 0, UploadFactor: 1}),
		IndexerID:        Is("7"),
		IndexerTags:      Is([]string{"Private"}),
		Size:             Is(int64(60_000_000_000)),
		Year:             Is(2021),
		Season:           Is(0),
		Episode:          Is(0),
		Month:            Is(3),
		Day:              Is(14),
		Seeders:          Is(25),
		Leechers:         Is(2),
		LogScore:         Is(100),
		Age:              Is(90 * time.Minute),
		HasLog:           Is(false),
		HasCue:           Is(true),
		Hybrid:           Is(false),
		InLibrary:        Is(true),
	}
}

func evaluate(t *testing.T, facts *Facts, conditions ...Condition) Result {
	t.Helper()
	set, err := Compile(conditions, dotnetregex.NewCache(64))
	if err != nil {
		t.Fatal(err)
	}
	fast := set.Evaluate(context.Background(), NewInput(facts), false)
	explained := set.Evaluate(context.Background(), NewInput(facts), true)
	if fast.Outcome != explained.Outcome {
		t.Fatalf("fast %v and explain %v outcomes differ", fast.Outcome, explained.Outcome)
	}
	return explained
}

// TestConditionTypes runs one passing and one failing condition per type.
func TestConditionTypes(t *testing.T) {
	tests := []struct {
		name       string
		pass, fail Condition
	}{
		{"release_title", Condition{Type: ReleaseTitle, Patterns: []string{`\bREMUX\b`}}, Condition{Type: ReleaseTitle, Patterns: []string{`\bWEB[-.]?DL\b`}}},
		{"release_group", Condition{Type: ReleaseGroup, Patterns: []string{`^quayside$`}}, Condition{Type: ReleaseGroup, Patterns: []string{`^FLUX$`}}},
		{"edition", Condition{Type: Edition, Patterns: []string{`director'?s.?cut`}}, Condition{Type: Edition, Patterns: []string{`theatrical`}}},
		{"description", Condition{Type: Description, Patterns: []string{`invented`}}, Condition{Type: Description, Patterns: []string{`real`}}},
		{"uploader", Condition{Type: Uploader, Patterns: []string{`^harbor`}}, Condition{Type: Uploader, Patterns: []string{`^anon`}}},
		{"category", Condition{Type: Category, Patterns: []string{`UHD`}}, Condition{Type: Category, Patterns: []string{`TV`}}},
		{"tracker_tags", Condition{Type: TrackerTags, Patterns: []string{`^hdr$`}}, Condition{Type: TrackerTags, Patterns: []string{`^sd$`}}},
		{"parsed_title", Condition{Type: ParsedTitle, Patterns: []string{`^Lantern Harbor$`}}, Condition{Type: ParsedTitle, Patterns: []string{`Lighthouse`}}},
		{"source", Condition{Type: Source, Values: []string{"web_dl", "Blu-Ray"}}, Condition{Type: Source, Values: []string{"webrip"}}},
		{"resolution", Condition{Type: Resolution, Values: []string{"2160p"}}, Condition{Type: Resolution, Values: []string{"1080p"}}},
		{"quality_modifier", Condition{Type: QualityModifier, Values: []string{"REMUX"}}, Condition{Type: QualityModifier, Values: []string{"brdisk"}}},
		{"codec", Condition{Type: Codec, Values: []string{"h265"}}, Condition{Type: Codec, Values: []string{"h264"}}},
		{"hdr", Condition{Type: HDR, Values: []string{"Dolby Vision"}}, Condition{Type: HDR, Values: []string{"hlg"}}},
		{"audio", Condition{Type: Audio, Values: []string{"atmos"}}, Condition{Type: Audio, Values: []string{"aac"}}},
		{"container", Condition{Type: Container, Values: []string{"mkv"}}, Condition{Type: Container, Values: []string{"mp4"}}},
		{"announce_type", Condition{Type: AnnounceType, Values: []string{"NEW"}}, Condition{Type: AnnounceType, Values: []string{"promo"}}},
		{"origin", Condition{Type: Origin, Values: []string{"internal"}}, Condition{Type: Origin, Values: []string{"p2p"}}},
		{"bit_depth", Condition{Type: BitDepth, Values: []string{"10"}}, Condition{Type: BitDepth, Values: []string{"8"}}},
		{"quality", Condition{Type: Quality, Values: []string{"Remux-2160p"}}, Condition{Type: Quality, Values: []string{"bluray-2160p"}}},
		{"protocol", Condition{Type: Protocol, Values: []string{"torrent"}}, Condition{Type: Protocol, Values: []string{"usenet"}}},
		{"language", Condition{Type: Language, Values: []string{"en"}}, Condition{Type: Language, Values: []string{"de"}}},
		{"language original", Condition{Type: Language, Values: []string{"original"}}, Condition{Type: Language, Values: []string{"ja"}}},
		{"language except", Condition{Type: Language, Values: []string{"en"}, Except: true}, Condition{Type: Language, Values: []string{"en", "fr"}, Except: true}},
		{"indexer_flag", Condition{Type: IndexerFlag, Values: []string{"G_Internal"}}, Condition{Type: IndexerFlag, Values: []string{"ptp_golden"}}},
		{"indexer_flag view", Condition{Type: IndexerFlag, Values: []string{"freeleech"}}, Condition{Type: IndexerFlag, Values: []string{"halfleech", "double_upload"}}},
		{"indexer", Condition{Type: Indexer, Values: []string{"3", "tag:private"}}, Condition{Type: Indexer, Values: []string{"3", "tag:public"}}},
		{"size", Condition{Type: Size, Min: ptr(50e9), Max: ptr(60e9)}, Condition{Type: Size, Min: ptr(60e9)}},
		{"year", Condition{Type: Year, Min: ptr(2021), Max: ptr(2021)}, Condition{Type: Year, Max: ptr(2020)}},
		{"month", Condition{Type: Month, Min: ptr(3), Max: ptr(3)}, Condition{Type: Month, Min: ptr(4)}},
		{"day", Condition{Type: Day, Max: ptr(14)}, Condition{Type: Day, Max: ptr(13)}},
		{"season", Condition{Type: Season, Max: ptr(0)}, Condition{Type: Season, Min: ptr(1)}},
		{"episode", Condition{Type: Episode, Max: ptr(0)}, Condition{Type: Episode, Min: ptr(1)}},
		{"freeleech_percent", Condition{Type: FreeleechPercent, Min: ptr(100)}, Condition{Type: FreeleechPercent, Max: ptr(50)}},
		{"seeders", Condition{Type: Seeders, Min: ptr(10)}, Condition{Type: Seeders, Min: ptr(26)}},
		{"leechers", Condition{Type: Leechers, Max: ptr(2)}, Condition{Type: Leechers, Max: ptr(1)}},
		{"log_score", Condition{Type: LogScore, Min: ptr(100)}, Condition{Type: LogScore, Max: ptr(99)}},
		{"age", Condition{Type: Age, Min: ptr(60), Max: ptr(120)}, Condition{Type: Age, Max: ptr(60)}},
		{"has_cue", Condition{Type: HasCue}, Condition{Type: HasLog}},
		{"scene", Condition{Type: Scene}, Condition{Type: Hybrid}},
		{"library_match", Condition{Type: LibraryMatch}, Condition{Type: LibraryMatch, Negate: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := evaluate(t, baseFacts(), tt.pass); got.Outcome != Pass {
				t.Fatalf("pass case = %v", got.Outcome)
			}
			if got := evaluate(t, baseFacts(), tt.fail); got.Outcome != Fail {
				t.Fatalf("fail case = %v", got.Outcome)
			}
			tt.fail.Negate = !tt.fail.Negate
			if got := evaluate(t, baseFacts(), tt.fail); got.Outcome != Pass {
				t.Fatalf("negated fail case = %v", got.Outcome)
			}
		})
	}
	tested := map[Type]bool{}
	for _, tt := range tests {
		tested[tt.pass.Type], tested[tt.fail.Type] = true, true
	}
	for _, typ := range Types() {
		if !tested[typ] && typ != ReleaseType && typ != RecordLabel && typ != Media && typ != AudioFormat {
			t.Errorf("type %s has no test", typ)
		}
	}
}

// Media, audio format, record label and release type are empty for this
// movie: a known-empty value never matches and its negation does.
func TestKnownEmptyValues(t *testing.T) {
	for _, c := range []Condition{
		{Type: ReleaseType, Values: []string{"season_pack"}},
		{Type: Media, Values: []string{"cd"}},
		{Type: AudioFormat, Values: []string{"flac"}},
		{Type: RecordLabel, Patterns: []string{`.*`}},
	} {
		if got := evaluate(t, baseFacts(), c); got.Outcome != Fail {
			t.Fatalf("%s on empty value = %v", c.Type, got.Outcome)
		}
		c.Negate = true
		if got := evaluate(t, baseFacts(), c); got.Outcome != Pass {
			t.Fatalf("negated %s on empty value = %v", c.Type, got.Outcome)
		}
	}
}

func TestReleaseTitleMatchesFileName(t *testing.T) {
	facts := baseFacts()
	c := Condition{Type: ReleaseTitle, Patterns: []string{`\.mkv$`}}
	if got := evaluate(t, facts, c); got.Outcome != Fail {
		t.Fatalf("title only = %v", got.Outcome)
	}
	facts.FileName = Is("Lantern.Harbor.2021.2160p.mkv")
	got := evaluate(t, facts, c)
	if got.Outcome != Pass || got.Groups[0].Checks[0].Value != facts.FileName.Value {
		t.Fatalf("file name = %+v", got)
	}
}

func TestSizeBounds(t *testing.T) {
	facts := baseFacts()
	facts.Size = Is(int64(1000))
	// min < size <= max (EVL-040).
	if evaluate(t, facts, Condition{Type: Size, Min: ptr(1000), Max: ptr(2000)}).Outcome != Fail {
		t.Fatal("size equal to min matched")
	}
	if evaluate(t, facts, Condition{Type: Size, Min: ptr(500), Max: ptr(1000)}).Outcome != Pass {
		t.Fatal("size equal to max did not match")
	}
	// Other ranges include both bounds.
	facts.Year = Is(2000)
	if evaluate(t, facts, Condition{Type: Year, Min: ptr(2000), Max: ptr(2000)}).Outcome != Pass {
		t.Fatal("year bounds are not inclusive")
	}
}

func TestLanguageNullAndUnknown(t *testing.T) {
	facts := baseFacts()
	facts.Languages = Is[[]string](nil)
	for _, negate := range []bool{false, true} {
		got := evaluate(t, facts, Condition{Type: Language, Values: []string{"en"}, Negate: negate})
		if got.Outcome != Fail {
			t.Fatalf("known-null language with negate=%v = %v", negate, got.Outcome)
		}
	}
	facts.Languages = Is([]string{"Unknown"})
	if evaluate(t, facts, Condition{Type: Language, Values: []string{"en"}, Except: true}).Outcome != Pass {
		t.Fatal("an unknown language is not English")
	}
	facts.OriginalLanguage = Known[string]{}
	got := evaluate(t, facts, Condition{Type: Language, Values: []string{"original"}})
	if got.Outcome != Unknown || got.Unknown[0].Fact != FactOriginalLanguage {
		t.Fatalf("unknown original language = %+v", got)
	}
	facts.Languages = Is([]string{"pt-BR"})
	if evaluate(t, facts, Condition{Type: Language, Values: []string{"pt-br"}}).Outcome != Pass ||
		evaluate(t, facts, Condition{Type: Language, Values: []string{"pt"}}).Outcome != Fail {
		t.Fatal("regional languages must match exactly")
	}
	if evaluate(t, facts, Condition{Type: Language, Values: []string{"any"}}).Outcome != Pass {
		t.Fatal("any did not match a known language")
	}
}

// TestUnknownFacts covers EVL-042: an Unknown fact satisfies neither
// polarity and names the fact.
func TestUnknownFacts(t *testing.T) {
	unknown := &Facts{Title: "Lantern.Harbor.2021.1080p.WEB-DL-QUAYSIDE"}
	for _, typ := range Types() {
		if typ == ReleaseTitle {
			continue // the title is always known
		}
		c := Condition{Type: typ, Patterns: []string{"x"}, Values: []string{"x"}, Min: ptr(0)}
		for _, negate := range []bool{false, true} {
			c.Negate = negate
			got := evaluate(t, unknown, c)
			if got.Outcome != Unknown || len(got.Unknown) != 1 || got.Unknown[0].Reason != ReasonFactUnknown {
				t.Fatalf("%s negate=%v on unknown fact = %+v", typ, negate, got)
			}
		}
	}
	if got := evaluate(t, unknown, Condition{Type: Size, Min: ptr(1)}); got.Unknown[0].Fact.EnrichField() != "size" {
		t.Fatalf("size is not enrichable: %+v", got.Unknown)
	}
	if got := evaluate(t, unknown, Condition{Type: Source, Values: []string{"bluray"}}); got.Unknown[0].Fact.EnrichField() != "" {
		t.Fatal("parser facts are not enrichable")
	}
}

// TestGroupSemantics checks EVL-039 against its formula
// !(any(required ∧ ¬pass) ∨ all(¬pass)) for every combination of up to
// three conditions of one type.
func TestGroupSemantics(t *testing.T) {
	type spec struct{ required, pass bool }
	var combos [][]spec
	var walk func(prefix []spec)
	walk = func(prefix []spec) {
		if len(prefix) > 0 {
			combos = append(combos, append([]spec(nil), prefix...))
		}
		if len(prefix) == 3 {
			return
		}
		for _, s := range []spec{{false, false}, {false, true}, {true, false}, {true, true}} {
			walk(append(prefix, s))
		}
	}
	walk(nil)
	for _, combo := range combos {
		var conditions []Condition
		anyRequiredFails, allFail := false, true
		for _, s := range combo {
			pattern := `QUAYSIDE`
			if !s.pass {
				pattern = `FLUX`
			}
			conditions = append(conditions, Condition{Type: ReleaseGroup, Required: s.required, Patterns: []string{pattern}})
			anyRequiredFails = anyRequiredFails || (s.required && !s.pass)
			allFail = allFail && !s.pass
		}
		want := matched(!(anyRequiredFails || allFail))
		if got := evaluate(t, baseFacts(), conditions...).Outcome; got != want {
			t.Errorf("%+v = %v, want %v", combo, got, want)
		}
	}
}

func TestTypesCombineWithAnd(t *testing.T) {
	group := Condition{Type: ReleaseGroup, Patterns: []string{`QUAYSIDE`}}
	resolution := Condition{Type: Resolution, Values: []string{"1080p"}}
	if evaluate(t, baseFacts(), group, resolution).Outcome != Fail {
		t.Fatal("a failing type group did not fail the set")
	}
	resolution.Values = []string{"720p", "2160p"}
	if evaluate(t, baseFacts(), group, resolution).Outcome != Pass {
		t.Fatal("values inside one condition are alternatives")
	}
}

func TestNegatedRequired(t *testing.T) {
	// "Must not contain": a required negated condition.
	notRemux := Condition{Type: QualityModifier, Values: []string{"remux"}, Negate: true, Required: true}
	if evaluate(t, baseFacts(), notRemux).Outcome != Fail {
		t.Fatal("required negated condition matched")
	}
	facts := baseFacts()
	facts.QualityModifier = Is("none")
	if evaluate(t, facts, notRemux).Outcome != Pass {
		t.Fatal("required negated condition did not match")
	}
}

func TestUnknownResolution(t *testing.T) {
	facts := baseFacts()
	facts.Size = Known[int64]{}
	size := Condition{Name: "big", Type: Size, Min: ptr(1e9), Required: true}
	group := Condition{Name: "group", Type: ReleaseGroup, Patterns: []string{`QUAYSIDE`}}
	got := evaluate(t, facts, size, group)
	if got.Outcome != Unknown || len(got.Unknown) != 1 || got.Unknown[0].Name != "big" {
		t.Fatalf("unknown required size = %+v", got)
	}
	// A definite failure elsewhere decides the set, so nothing is unknown.
	group.Patterns = []string{`FLUX`}
	if got := evaluate(t, facts, size, group); got.Outcome != Fail || got.Unknown != nil {
		t.Fatalf("definite failure = %+v", got)
	}
	// An optional unknown next to a passing condition does not matter.
	optional := Condition{Type: Size, Min: ptr(1e9)}
	other := Condition{Type: Size, Max: ptr(1e9)}
	facts.Size = Known[int64]{}
	if got := evaluate(t, facts, optional, other); got.Outcome != Unknown || len(got.Unknown) != 2 {
		t.Fatalf("all-unknown group = %+v", got)
	}
}

func TestPatternTimeoutIsUnknown(t *testing.T) {
	facts := &Facts{Title: strings.Repeat("a", 5000) + "!"}
	set, err := Compile([]Condition{{Name: "slow", Type: ReleaseTitle, Patterns: []string{`^(a+)+$`}}}, dotnetregex.NewCache(4))
	if err != nil {
		t.Fatal(err)
	}
	timeouts := 0
	in := NewInput(facts)
	in.OnPatternTimeout = func() { timeouts++ }
	for _, negate := range []bool{false, true} {
		_ = negate
		got := set.Evaluate(context.Background(), in, true)
		if got.Outcome != Unknown || got.Unknown[0].Reason != ReasonPatternTimeout {
			t.Fatalf("timeout = %+v", got)
		}
	}
	if timeouts != 1 || !set.Patterns()[0].Slow() {
		t.Fatalf("timeouts counted %d, slow %v; the memo must run the pattern once", timeouts, set.Patterns()[0].Slow())
	}
}

func TestDeadlineIsUnknown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	set, err := Compile([]Condition{{Type: ReleaseGroup, Patterns: []string{`QUAYSIDE`}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := set.Evaluate(ctx, NewInput(baseFacts()), false)
	if got.Outcome != Unknown || got.Unknown[0].Reason != ReasonEvalDeadline {
		t.Fatalf("cancelled evaluation = %+v", got)
	}
}

func TestRequiredFirstShortCircuit(t *testing.T) {
	facts := baseFacts()
	set, err := Compile([]Condition{
		{Name: "optional", Type: ReleaseTitle, Patterns: []string{`REMUX`}},
		{Name: "required", Type: Resolution, Values: []string{"480p"}, Required: true},
	}, dotnetregex.NewCache(4))
	if err != nil {
		t.Fatal(err)
	}
	in := NewInput(facts)
	if got := set.Evaluate(context.Background(), in, false); got.Outcome != Fail || got.Groups != nil {
		t.Fatalf("fast result = %+v", got)
	}
	if len(in.memo) != 0 {
		t.Fatal("a pattern ran after a required condition failed")
	}
	got := set.Evaluate(context.Background(), in, true)
	if len(got.Groups) != 2 || got.Groups[0].Checks[0].Outcome != Pass || got.Groups[1].Outcome != Fail {
		t.Fatalf("explain trace = %+v", got.Groups)
	}
	if check := got.Groups[0].Checks[0]; check.Pattern != 0 || check.Span.Length != len("REMUX") {
		t.Fatalf("trace lacks the matched span: %+v", check)
	}
}

func TestCompileErrors(t *testing.T) {
	tests := []struct {
		condition Condition
		want      error
	}{
		{Condition{Type: "bogus"}, ErrUnknownType},
		{Condition{Type: ExternalWebhook}, ErrUnsupportedType},
		{Condition{Type: ReleaseTitle}, ErrMissingParameter},
		{Condition{Type: Source}, ErrMissingParameter},
		{Condition{Type: Source, Values: []string{" - "}}, ErrMissingParameter},
		{Condition{Type: Size}, ErrMissingParameter},
		{Condition{Type: Size, Min: ptr(2), Max: ptr(1)}, ErrInvalidRange},
		{Condition{Type: ReleaseTitle, Patterns: []string{`ok`, `(`}}, ErrPattern},
		{Condition{Type: ReleaseTitle, Patterns: []string{`\p{IsNotABlock}`}}, dotnetregex.ErrUnknownBlock},
	}
	for _, tt := range tests {
		tt.condition.Name = "c"
		_, err := Compile([]Condition{{Name: "fine", Type: Scene}, tt.condition}, nil)
		var located *Error
		if !errors.Is(err, tt.want) || !errors.As(err, &located) || located.Condition != "c" {
			t.Errorf("%+v: err = %v, want %v", tt.condition, err, tt.want)
		}
	}
}

// FuzzCompile feeds arbitrary conditions to the compiler and evaluator. It
// must not panic, fast and explain modes must agree, and a pattern that
// compiles must give the same result with and without its prefilter.
func FuzzCompile(f *testing.F) {
	f.Add("release_title", `(?<=^|[\s.-])QUAYSIDE\b`, "x", 0.0, 1.0, false, true, false)
	f.Add("language", "", "original", 0.0, 0.0, true, false, true)
	f.Add("size", "", "", 1e9, 1e12, false, false, false)
	f.Add("edition", `\p{IsGreek}|cut`, "", 0.0, 0.0, false, true, false)
	f.Add("indexer_flag", "", "ptp_golden", 0.0, 0.0, true, true, false)
	types := Types()
	f.Fuzz(func(t *testing.T, typ, pattern, value string, low, high float64, negate, required, except bool) {
		if len(pattern) > 256 || len(value) > 64 {
			return
		}
		conditions := []Condition{
			{Name: "a", Type: Type(typ), Patterns: []string{pattern}, Values: []string{value}, Min: &low, Max: &high, Negate: negate, Required: required, Except: except},
			{Name: "b", Type: types[int(uint(len(pattern)+len(value)))%len(types)], Patterns: []string{value}, Values: []string{value}, Min: &low, Negate: !negate},
		}
		set, err := Compile(conditions, dotnetregex.NewCache(8))
		if err != nil {
			var located *Error
			if !errors.As(err, &located) {
				t.Fatalf("unlocated compile error: %v", err)
			}
			return
		}
		facts := baseFacts()
		facts.Title = value + "." + pattern
		fast := set.Evaluate(context.Background(), NewInput(facts), false)
		explained := set.Evaluate(context.Background(), NewInput(facts), true)
		if fast.Outcome != explained.Outcome {
			t.Fatalf("fast %v != explain %v", fast.Outcome, explained.Outcome)
		}
		for _, re := range set.Patterns() {
			text := dotnetregex.NewText(facts.Title)
			_, a, errA := re.Match(text)
			_, b, errB := re.MatchUnfiltered(text)
			if errA == nil && errB == nil && a != b {
				t.Fatalf("prefilter changed a result")
			}
		}
	})
}
