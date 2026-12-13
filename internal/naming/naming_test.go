package naming

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

type fixtureMovie struct {
	Title                string   `json:"title"`
	OriginalTitle        string   `json:"original_title"`
	Collection           string   `json:"collection"`
	Certification        string   `json:"certification"`
	Year                 int      `json:"year"`
	IMDbID               string   `json:"imdb_id"`
	TMDbID               int      `json:"tmdb_id"`
	EditionTags          string   `json:"edition_tags"`
	QualityTitle         string   `json:"quality_title"`
	QualityRevision      string   `json:"quality_revision"`
	ReleaseGroup         string   `json:"release_group"`
	CustomFormats        []string `json:"custom_formats"`
	OriginalReleaseTitle string   `json:"original_release_title"`
	OriginalFilename     string   `json:"original_filename"`
}

type fixtureWarning struct {
	Code      Code   `json:"code"`
	Component int    `json:"component"`
	Token     string `json:"token"`
}

type renderCase struct {
	Name      string `json:"name"`
	Template  string `json:"template"`
	Slot      Slot   `json:"slot"`
	Extension string `json:"extension"`
	Options   struct {
		Colon       ColonMode   `json:"colon"`
		CustomColon string      `json:"custom_colon"`
		Illegal     IllegalMode `json:"illegal"`
	} `json:"options"`
	Movie       fixtureMovie `json:"movie"`
	TitleRepeat *struct {
		Unit  string `json:"unit"`
		Count int    `json:"count"`
	} `json:"title_repeat"`
	WantPath       *string          `json:"want_path"`
	WantPathLen    *int             `json:"want_path_len"`
	WantPathPrefix string           `json:"want_path_prefix"`
	WantPathSuffix string           `json:"want_path_suffix"`
	WantWarnings   []fixtureWarning `json:"want_warnings"`
}

func (c renderCase) context() Context {
	m := c.Movie
	if c.TitleRepeat != nil {
		m.Title = strings.Repeat(c.TitleRepeat.Unit, c.TitleRepeat.Count)
	}
	return Context{
		Slot:      c.Slot,
		Options:   Options{Colon: c.Options.Colon, CustomColon: c.Options.CustomColon, Illegal: c.Options.Illegal},
		Extension: c.Extension,
		Movie: Movie{
			Title: m.Title, OriginalTitle: m.OriginalTitle, Collection: m.Collection,
			Certification: m.Certification, Year: m.Year, IMDbID: m.IMDbID, TMDbID: m.TMDbID,
			EditionTags: m.EditionTags, QualityTitle: m.QualityTitle, QualityRevision: m.QualityRevision,
			ReleaseGroup: m.ReleaseGroup, CustomFormats: m.CustomFormats,
			OriginalReleaseTitle: m.OriginalReleaseTitle, OriginalFilename: m.OriginalFilename,
		},
	}
}

func loadFixture(t *testing.T, name string, into any) {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func TestRenderFixtures(t *testing.T) {
	var fixture struct {
		Cases []struct {
			renderCase
			Note string `json:"note"`
		} `json:"cases"`
	}
	loadFixture(t, "render.json", &fixture)
	if len(fixture.Cases) == 0 {
		t.Fatal("no cases")
	}
	seen := map[string]bool{}
	for _, c := range fixture.Cases {
		if seen[c.Name] {
			t.Errorf("duplicate case name %q", c.Name)
		}
		seen[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			ctx := c.context()
			path, warnings := Render(c.Template, ctx)
			switch {
			case c.WantPath != nil:
				if path != *c.WantPath {
					t.Errorf("path = %q, want %q", path, *c.WantPath)
				}
			case c.WantPathLen == nil:
				t.Fatal("case has neither want_path nor want_path_len")
			}
			if c.WantPathLen != nil && len(path) != *c.WantPathLen {
				t.Errorf("len(path) = %d, want %d", len(path), *c.WantPathLen)
			}
			if !strings.HasPrefix(path, c.WantPathPrefix) || !strings.HasSuffix(path, c.WantPathSuffix) {
				t.Errorf("path = %q, want prefix %q and suffix %q", path, c.WantPathPrefix, c.WantPathSuffix)
			}
			var want []Warning
			for _, w := range c.WantWarnings {
				want = append(want, Warning(w))
			}
			if !reflect.DeepEqual(warnings, want) {
				t.Errorf("warnings = %+v, want %+v", warnings, want)
			}
			checkSafe(t, path, warnings)
			if again, againWarnings := Render(c.Template, ctx); again != path || !reflect.DeepEqual(againWarnings, warnings) {
				t.Errorf("second render differs: %q %+v", again, againWarnings)
			}
		})
	}
}

func TestValidateFixtures(t *testing.T) {
	var fixture struct {
		Cases []struct {
			Name       string `json:"name"`
			Template   string `json:"template"`
			Slot       Slot   `json:"slot"`
			WantIssues []struct {
				Code     Code     `json:"code"`
				Severity Severity `json:"severity"`
				Offset   int      `json:"offset"`
				Token    string   `json:"token"`
			} `json:"want_issues"`
			Note string `json:"note"`
		} `json:"cases"`
	}
	loadFixture(t, "validate.json", &fixture)
	if len(fixture.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var want []Issue
			for _, issue := range c.WantIssues {
				want = append(want, Issue(issue))
			}
			if got := Validate(c.Template, c.Slot); !reflect.DeepEqual(got, want) {
				t.Errorf("issues = %+v, want %+v", got, want)
			}
		})
	}
}

// checkSafe asserts the path contract of the package documentation.
func checkSafe(t *testing.T, path string, warnings []Warning) {
	t.Helper()
	emptyWarned := len(warnings) > 0 && warnings[len(warnings)-1] == Warning{Code: CodeEmptyPath, Component: -1}
	if (path == "") != emptyWarned {
		t.Errorf("path %q, empty_path warned = %v", path, emptyWarned)
	}
	if path == "" {
		return
	}
	if !utf8.ValidString(path) {
		t.Errorf("path %q is not valid UTF-8", path)
	}
	for _, component := range strings.Split(path, "/") {
		switch {
		case component == "", component == ".", component == "..":
			t.Errorf("path %q has component %q", path, component)
		case len(component) > MaxComponentBytes:
			t.Errorf("component of %d bytes in %q", len(component), path)
		case strings.ContainsAny(component, "\\<>:\"|?*\u202e\u2028\u00a0"), strings.ContainsFunc(component, unicode.IsControl):
			t.Errorf("illegal character in component %q", component)
		case strings.Trim(component, " .") != component:
			t.Errorf("component %q starts or ends with a space or dot", component)
		}
		stem, _, _ := strings.Cut(component, ".")
		if reservedName(strings.TrimRight(stem, " ")) {
			t.Errorf("component %q is a reserved device name", component)
		}
	}
}

func TestTokenDefinitions(t *testing.T) {
	for _, def := range MovieTokens() {
		if def.Name == "" || def.value == nil {
			t.Errorf("incomplete token %+v", def)
		}
		if def.Scope != ScopeContainer && def.Scope != ScopeFile {
			t.Errorf("%s: scope %q", def.Name, def.Scope)
		}
		if def.Truncatable && def.Kind != KindText {
			t.Errorf("%s: only text is truncatable", def.Name)
		}
		if def.Identity && def.Scope != ScopeContainer {
			t.Errorf("%s: an identity token must be usable in a folder", def.Name)
		}
		if lookup(def.Name) == nil || lookup(strings.ToUpper(strings.ReplaceAll(def.Name, " ", "."))) == nil {
			t.Errorf("%s: lookup failed", def.Name)
		}
		// Every token validates and renders in the file slot.
		template := "{Movie Title} {" + def.Name + "}"
		if issues := Validate(template, SlotFile); len(issues) != 0 {
			t.Errorf("%s: %+v", def.Name, issues)
		}
		containerIssues := Validate(template, SlotContainerFolder)
		if rejected := HasErrors(containerIssues); rejected != (def.Scope == ScopeFile) {
			t.Errorf("%s: container rejected = %v, issues %+v", def.Name, rejected, containerIssues)
		}
	}
}

func TestMovieTokensReturnsCopy(t *testing.T) {
	tokens := MovieTokens()
	tokens[0].Name = "changed"
	if MovieTokens()[0].Name == "changed" {
		t.Fatal("MovieTokens exposes the registry")
	}
}

func TestParseToken(t *testing.T) {
	cases := []struct {
		template                   string
		prefix, name, args, suffix string
		ok                         bool
	}{
		{"{Movie Title}", "", "Movie Title", "", "", true},
		{"{(Release Year)}", "(", "Release Year", "", ")", true},
		{"{-Release Group}", "-", "Release Group", "", "", true},
		{"{ [Quality.Full] }", " [", "Quality.Full", "", "] ", true},
		{"{Release Year:00}", "", "Release Year", "00", "", true},
		{"{Movie Title:30 -}", "", "Movie Title", "30", " -", true},
		{"{Movie Title:EN+DE)}", "", "Movie Title", "EN+DE", ")", true},
		{"{Movie-Title-}", "", "Movie-Title", "", "-", true},
		{"{Movie  Title}", "", "", "", "", false},
		{"{Movie Title:}", "", "", "", "", false},
		{"{Movie Title: }", "", "", "", "", false},
		{"{}", "", "", "", "", false},
		{"{ }", "", "", "", "", false},
		{"{Movie Title", "", "", "", "", false},
		{"{Movie/Title}", "", "", "", "", false},
		{"{Movie Title)(}", "", "", "", "", false},
		{"{Mövie}", "", "", "", "", false},
	}
	for _, c := range cases {
		seg, end, ok := matchToken(c.template, 0)
		if ok != c.ok {
			t.Errorf("%q: ok = %v", c.template, ok)
			continue
		}
		if !ok {
			continue
		}
		if end != len(c.template) || seg.text != c.template || seg.prefix != c.prefix || seg.name != c.name || seg.args != c.args || seg.suffix != c.suffix {
			t.Errorf("%q: %+v", c.template, seg)
		}
	}
}

func TestOptionDefaults(t *testing.T) {
	ctx := Context{Slot: SlotFile, Movie: Movie{Title: `Dusk: A "Tale"? Part 1/2`}}
	want, _ := Render("{Movie Title}", Context{Slot: SlotFile, Movie: ctx.Movie, Options: Options{Colon: ColonSmart, Illegal: IllegalReplace}})
	if want != "Dusk - A Tale! Part 1+2" {
		t.Fatalf("smart/replace = %q", want)
	}
	for _, options := range []Options{{}, {Colon: "bogus", Illegal: "bogus"}} {
		ctx.Options = options
		if got, _ := Render("{Movie Title}", ctx); got != want {
			t.Errorf("%+v: %q, want %q", options, got, want)
		}
	}
}

// hostile values and templates for the invariant and fuzz tests.
var hostile = []string{
	"", " ", ".", "..", "...", "../..", "../../etc/passwd", "/", "//", "/abs", "\\", `..\..\x`, `C:\Windows`,
	"CON", "con", "nul.txt", "COM1", "LPT9", "COM¹", "aux ", "PRN.", "a/b", "a\x00b", "a\nb", "\x7f",
	"\xff\xfe", "{Movie Title}", "{{", "}}", "{", "}", ":", "::", ": ", "<>|\"?*", "---", "___", " . - _ ",
	"()", "[ ]", "{}", "é", "日本語", strings.Repeat("a", 300), strings.Repeat("日", 200), strings.Repeat(".", 300),
	strings.Repeat("a", 254) + "é", "x" + strings.Repeat(" ", 300) + "y", "\u202e", "name:stream",
}

var hostileTemplates = []string{
	"{Movie Title}", "{Movie Title} ({Release Year})", "{Movie Collection}/{Movie Title}/{Movie Title} {[Quality Full]}{-Release Group}",
	"../{Movie Title}", "/{Movie Title}", "{Movie Title}/", "{Movie Title}//{Edition Tags}", "./{Movie Title}/..",
	`..\{Movie Title}`, "{Original Title}", "{Original Filename}", "{Custom Formats}", "{Movie Nope}/{Edition Tags}",
	"{tmdb-{TmdbId}} {edition-{Edition Tags}}", "{Movie.Title:5}", "{MOVIE TITLE:bad}", "CON/{Movie Title}", "{{{Movie Title}}}",
	"{Movie Title}{Movie OriginalTitle}{Movie Collection}", "x{Movie Title}.", "{Movie Title} .", "", "/", "{", "}",
}

func hostileContext(value string, slot Slot, options Options) Context {
	return Context{Slot: slot, Options: options, Extension: ".mkv", Movie: Movie{
		Year: 2001, TMDbID: 1001,
		Title: value, OriginalTitle: value, Collection: value, Certification: value, IMDbID: value,
		EditionTags: value, QualityTitle: value, QualityRevision: value, ReleaseGroup: value,
		CustomFormats: []string{value, value}, OriginalReleaseTitle: value, OriginalFilename: value,
	}}
}

func TestRenderIsSafeForHostileInput(t *testing.T) {
	optionSets := []Options{
		{}, {Illegal: IllegalDelete}, {Colon: ColonDelete}, {Colon: ColonSpaceDashSpace},
		{Colon: ColonCustom, CustomColon: "/../"}, {Colon: ColonCustom, CustomColon: ":\\\x00"},
	}
	templates := append(append([]string{}, hostileTemplates...), hostile...)
	for _, template := range templates {
		for _, value := range hostile {
			for _, slot := range []Slot{SlotFile, SlotContainerFolder} {
				for _, options := range optionSets {
					path, warnings := Render(template, hostileContext(value, slot, options))
					checkSafe(t, path, warnings)
					if t.Failed() {
						t.Fatalf("template %q value %q slot %s options %+v", template, value, slot, options)
					}
					// A value never adds a component.
					if got, limit := strings.Count(path, "/"), strings.Count(template, "/"); got > limit {
						t.Fatalf("template %q value %q: %d separators in %q", template, value, got, path)
					}
				}
			}
		}
	}
}

func TestRequiredComponentFailsPath(t *testing.T) {
	cases := []struct {
		template string
		movie    Movie
		path     string
		codes    []Code
	}{
		{"{Movie Title}/Extras", Movie{Title: ".."}, "", []Code{CodeEmptyComponent, CodeEmptyPath}},
		{"{Movie Title}/Extras", Movie{Title: "---"}, "", []Code{CodeEmptyComponent, CodeEmptyPath}},
		{"{Movie Collection}/{Movie Title}", Movie{Title: "Dusk"}, "Dusk", []Code{CodeEmptyComponent}},
		{"{Movie Collection}/{Movie Title}", Movie{Collection: "Dusk Saga"}, "", []Code{CodeMissingValue, CodeEmptyComponent, CodeEmptyPath}},
	}
	for _, c := range cases {
		path, warnings := Render(c.template, Context{Slot: SlotContainerFolder, Movie: c.movie})
		var codes []Code
		for _, w := range warnings {
			codes = append(codes, w.Code)
		}
		if path != c.path || !reflect.DeepEqual(codes, c.codes) {
			t.Errorf("%q %+v: %q %v", c.template, c.movie, path, codes)
		}
	}
}

func TestRenderRefusesMisplacedPaths(t *testing.T) {
	long := strings.Repeat("g", 300)
	cases := []struct {
		name, template string
		movie          Movie
		codes          []Code
	}{
		{"file template loses its last component", "{Movie Title}/{Release Group}", Movie{Title: "Dusk"},
			[]Code{CodeEmptyComponent, CodeEmptyPath}},
		{"required title cut to nothing", "{Movie Title} [{Release Group}]", Movie{Title: strings.Repeat("日", 200), ReleaseGroup: long},
			[]Code{CodeTokenShortened, CodeComponentTruncated, CodeEmptyPath}},
	}
	for _, c := range cases {
		path, warnings := Render(c.template, Context{Slot: SlotFile, Extension: ".mkv", Movie: c.movie})
		var codes []Code
		for _, w := range warnings {
			codes = append(codes, w.Code)
		}
		if path != "" || !reflect.DeepEqual(codes, c.codes) {
			t.Errorf("%s: %q %v", c.name, path, codes)
		}
	}
}

func TestInvalidUTF8AndControlsAreDeletedBeforeArgs(t *testing.T) {
	for title, want := range map[string]string{
		"\xff\xff\xffab":             "ab",
		"a\x00\x01\x02\x03\x04bcdef": "abcd…",
		"Dusk\xc3":                   "Dusk",
		"\u202eksuD":                 "ksuD",
		"Dusk\u00a0Tide":             "Dusk…",
	} {
		if got, warnings := Render("{Movie Title:5}", Context{Slot: SlotContainerFolder, Movie: Movie{Title: title}}); got != want || warnings != nil {
			t.Errorf("%q: %q %+v, want %q", title, got, warnings, want)
		}
	}
}

func TestValidateMatchesRender(t *testing.T) {
	// Components Render would drop are errors, whatever they are made of.
	for _, middle := range []string{":", "<", "\u00a0", "\u202e", "..", " ", "()", "-"} {
		template := "{Movie Title}/" + middle + "/{Movie Title}"
		issues := Validate(template, SlotFile)
		if !slices.ContainsFunc(issues, func(i Issue) bool { return i.Code == CodeTraversal && i.Offset == len("{Movie Title}/") }) {
			t.Errorf("%q: %+v", template, issues)
		}
		if path, _ := Render(template, Context{Slot: SlotFile, Movie: Movie{Title: "Dusk"}}); path != "Dusk/Dusk" {
			t.Errorf("%q rendered %q", template, path)
		}
	}
	// A real U+FFFD in a literal is not a control character.
	if issues := Validate("{Movie Title} \ufffd", SlotFile); len(issues) != 0 {
		t.Errorf("U+FFFD: %+v", issues)
	}
	if issues := Validate("{Movie Title} \xff", SlotFile); len(issues) != 1 || issues[0].Code != CodeControlCharacter {
		t.Errorf("invalid byte: %+v", issues)
	}
}

func TestTruncateArgument(t *testing.T) {
	for template, want := range map[string]string{
		"{Movie Title:9}":                  "Dusk Tid…",
		"{Movie Title:6}":                  "Dusk…",
		"{Movie Title:1}":                  "…",
		"{Movie Title:19}":                 "Dusk Tide Returning",
		"{Movie.Title:9} ({Release Year})": "Dusk.Tid… (2001)",
	} {
		if got, warnings := Render(template, Context{Slot: SlotFile, Movie: Movie{Title: "Dusk Tide Returning", Year: 2001}}); got != want || warnings != nil {
			t.Errorf("%s: %q %+v, want %q", template, got, warnings, want)
		}
	}
}

func TestCleanComponent(t *testing.T) {
	for in, want := range map[string]string{
		"Dusk () [1080p]":      "Dusk [1080p]",
		"Dusk ([ ( ) ])":       "Dusk",
		"Dusk {}":              "Dusk {}",
		"Dusk (  ) - [x]":      "Dusk - [x]",
		"a..b--c__d  e":        "a.b-c_d e",
		"a.-.b":                "a.-.b",
		" . - _Dusk_ - . ":     "Dusk",
		"Dusk (.)":             "Dusk (.)",
		")(":                   ")(",
		"(((((((((())))))))))": "",
	} {
		if got := cleanComponent(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	// Linear: deeply nested brackets must not take quadratic time.
	nested := strings.Repeat("(", 1<<20) + strings.Repeat(")", 1<<20)
	if got := cleanComponent(nested); got != "" {
		t.Errorf("nested brackets left %d bytes", len(got))
	}
}

func TestInvalidExtensions(t *testing.T) {
	for _, extension := range []string{".", "mkv", "..mkv", ".m/kv", "./x", ".mkv ", ".tar.gz", "." + strings.Repeat("a", 17), ".é"} {
		path, warnings := Render("{Movie Title}", Context{Slot: SlotFile, Extension: extension, Movie: Movie{Title: "Dusk"}})
		want := []Warning{{Code: CodeInvalidExtension, Component: -1}, {Code: CodeEmptyPath, Component: -1}}
		if path != "" || !reflect.DeepEqual(warnings, want) {
			t.Errorf("%q: %q %+v", extension, path, warnings)
		}
	}
	if path, warnings := Render("{Movie Title}", Context{Slot: SlotContainerFolder, Extension: "/..", Movie: Movie{Title: "Dusk"}}); path != "Dusk" || warnings != nil {
		t.Errorf("container: %q %+v", path, warnings)
	}
}

func FuzzRender(f *testing.F) {
	for i, template := range hostileTemplates {
		f.Add(template, hostile[i%len(hostile)], hostile[(i*7)%len(hostile)], ".mkv", uint8(i))
	}
	f.Fuzz(func(t *testing.T, template, value, customColon, extension string, mode uint8) {
		options := Options{CustomColon: customColon}
		options.Colon = []ColonMode{ColonSmart, ColonDelete, ColonDash, ColonSpaceDash, ColonSpaceDashSpace, ColonCustom}[mode%6]
		if mode&0x40 != 0 {
			options.Illegal = IllegalDelete
		}
		slot := SlotFile
		if mode&0x80 != 0 {
			slot = SlotContainerFolder
		}
		ctx := hostileContext(value, slot, options)
		ctx.Extension = extension
		path, warnings := Render(template, ctx)
		checkSafe(t, path, warnings)
		if strings.Count(path, "/") > strings.Count(template, "/") {
			t.Errorf("value added a component: %q", path)
		}
		if again, againWarnings := Render(template, ctx); again != path || !reflect.DeepEqual(againWarnings, warnings) {
			t.Errorf("not deterministic")
		}
		// A template Validate accepts renders without template warnings.
		if !HasErrors(Validate(template, slot)) {
			for _, w := range warnings {
				switch w.Code {
				case CodeUnknownToken, CodeStrayBrace, CodeFileTokenInContainer, CodeInvalidArgs:
					t.Errorf("validated template %q warned %+v", template, w)
				}
			}
		}
	})
}
