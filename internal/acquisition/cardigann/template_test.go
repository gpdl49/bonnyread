package cardigann

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestRenderFixtures(t *testing.T) {
	data, err := os.ReadFile("testdata/render.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Name, Source, Want string
		Values             SearchValues
	}
	if err := json.Unmarshal(data, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, f := range fixtures {
		t.Run(f.Name, func(t *testing.T) {
			tmpl, err := Compile(f.Source)
			if err != nil {
				t.Fatal(err)
			}
			got, err := tmpl.Render(f.Values)
			if err != nil || got != f.Want {
				t.Fatalf("render = %q, %v; want %q", got, err, f.Want)
			}
		})
	}
}

func TestCompileErrors(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   error
	}{
		{"}}", ErrSyntax}, {"{{.Keywords", ErrSyntax}, {"{{ {{.Keywords}}", ErrSyntax},
		{"{{}}", ErrAction}, {"{{if .Keywords}}", ErrSyntax}, {"{{.Query.}}", ErrAction},
		{"{{.Query.Name | escape}}", ErrAction}, {`{{join .Categories "," extra}}`, ErrAction},
		{`{{join .Categories "\n"}}`, ErrAction}, {"{{.Config.}}", ErrAction},
		{strings.Repeat("x", MaxSourceBytes+1), ErrLimit},
		{strings.Repeat("{{.Keywords}}", MaxActions+1), ErrLimit},
	} {
		if _, err := Compile(tc.source); err != tc.want {
			t.Errorf("compile error = %v; want %v", err, tc.want)
		}
	}
}

func TestLimits(t *testing.T) {
	for _, source := range []string{strings.Repeat("x", MaxSourceBytes), strings.Repeat("{{.Keywords}}", MaxActions)} {
		if _, err := Compile(source); err != nil {
			t.Fatal(err)
		}
	}
	tmpl, err := Compile(`{{.Keywords}}{{join .Categories ","}}`)
	if err != nil {
		t.Fatal(err)
	}
	full := strings.Repeat("é", MaxOutputBytes/2)
	for _, tc := range []struct {
		v    SearchValues
		want string
		err  error
	}{
		{SearchValues{Keywords: full}, full, nil},
		{SearchValues{Keywords: full + "x"}, "", ErrLimit},
		{SearchValues{Categories: make([]string, MaxCategories)}, strings.Repeat(",", MaxCategories-1), nil},
		{SearchValues{Categories: make([]string, MaxCategories+1)}, "", ErrLimit},
		{SearchValues{Categories: []string{full, ""}}, "", ErrLimit},
		{SearchValues{Keywords: "prefix", Categories: []string{full}}, "", ErrLimit},
	} {
		got, err := tmpl.Render(tc.v)
		if got != tc.want || err != tc.err {
			t.Errorf("render size %d, error %v; want %d, %v", len(got), err, len(tc.want), tc.err)
		}
	}
}

func TestConditionalErrors(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   error
	}{
		{"{{else}}", ErrSyntax}, {"{{end}}", ErrSyntax},
		{"{{if .Keywords}}{{else}}{{else}}{{end}}", ErrSyntax},
		{"{{if .Keywords}}{{else}}", ErrSyntax},
		{"{{if .Keywords}}{{if .Query.Ep}}{{end}}", ErrSyntax},
		{"{{if .Keywords}}{{else if .Query.Q}}{{end}}", ErrAction},
		{"{{if .Query.Absent}}{{unknown .Config.secret}}{{end}}", ErrAction},
		{"{{if and .Keywords}}{{end}}", ErrAction},
		{`{{if eq .Keywords "x" "y"}}{{end}}`, ErrAction},
		{`{{if eq .Query.Q (.Keywords}}{{end}}`, ErrAction},
		{`{{if ne .Keywords "a\b"}}{{end}}`, ErrAction},
	} {
		if _, err := Compile(tc.source); err != tc.want {
			t.Errorf("%q: got %v, want %v", tc.source, err, tc.want)
		}
	}
}

func TestConditionalLimits(t *testing.T) {
	const start = "{{if .Keywords}}"
	const end = "{{end}}"
	nested := func(n int) string { return strings.Repeat(start, n) + "ok" + strings.Repeat(end, n) }
	if _, err := Compile(nested(MaxNesting + 1)); err != ErrLimit {
		t.Fatalf("nesting overflow: %v", err)
	}
	active := SearchValues{Keywords: "set"}
	overBudget := strings.Repeat(start+end, MaxEvaluatedConditions+1)
	largeList := SearchValues{Categories: make([]string, MaxCategories+1)}
	for _, tc := range []struct {
		name, source string
		values       SearchValues
		want         string
		err          error
	}{
		{"nesting boundary", nested(MaxNesting), active, "ok", nil},
		{"evaluation boundary", strings.Repeat(start+"."+end, MaxEvaluatedConditions), active, strings.Repeat(".", MaxEvaluatedConditions), nil},
		{"evaluation overflow discards prefix", "prefix" + overBudget, active, "", ErrLimit},
		{"skipped conditions cost nothing", start + overBudget + "{{else}}recent" + end, SearchValues{}, "recent", nil},
		{"skip oversized join", start + `{{join .Categories ","}}` + "{{else}}recent" + end, largeList, "recent", nil},
		{"selected oversized join", start + "recent{{else}}" + `{{join .Categories ","}}` + end, largeList, "", ErrLimit},
		{"skip oversized else value", start + "ok{{else}}{{.Query.Q}}" + end, SearchValues{Keywords: "set", Query: map[string]string{"Q": strings.Repeat("x", MaxOutputBytes+1)}}, "ok", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := Compile(tc.source)
			if err != nil {
				t.Fatal(err)
			}
			got, err := tmpl.Render(tc.values)
			if got != tc.want || err != tc.err {
				t.Fatalf("render = %q, %v; want %q, %v", got, err, tc.want, tc.err)
			}
		})
	}
}

func TestRangeLimits(t *testing.T) {
	const loop = "{{range .Categories}}"
	const end = "{{end}}"
	for _, source := range []string{loop + end, loop + loop + end + end} {
		tmpl, err := Compile(source)
		if err != nil {
			t.Fatal(err)
		}
		count := MaxCategories
		if source == loop+end {
			count++
		}
		got, err := tmpl.Render(SearchValues{Categories: make([]string, count)})
		if got != "" || err != ErrLimit {
			t.Fatalf("rendered %q, error %v", got, err)
		}
	}
	if _, err := Compile(loop + "{{else}}" + end); err != ErrSyntax {
		t.Fatalf("range else: %v", err)
	}
}

func TestExpressionNestingLimit(t *testing.T) {
	source := "{{if " + strings.Repeat("(", maxExpressionDepth+1) + ".True" + strings.Repeat(")", maxExpressionDepth+1) + "}}{{end}}"
	if _, err := Compile(source); err != ErrLimit {
		t.Fatalf("nested expression: %v", err)
	}
}

// Cardigann's textual function substitution absorbs one parenthesis after a
// final "(eq .a .b)" argument, so the unbalanced condition renders like the
// balanced one.
func TestStrayConditionParenthesis(t *testing.T) {
	const balanced = `{{ if and (.Keywords) (eq .Config.disablesort .False) }}sorted{{ else }}plain{{ end }}`
	stray := strings.Replace(balanced, ".False)", ".False))", 1)
	for _, values := range []SearchValues{
		{},
		{Keywords: "x"},
		{Keywords: "x", Config: map[string]string{"disablesort": "True"}},
	} {
		var got []string
		for _, source := range []string{balanced, stray} {
			tmpl, err := Compile(source)
			if err != nil {
				t.Fatalf("%q: %v", source, err)
			}
			out, err := tmpl.Render(values)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, out)
		}
		if got[0] != got[1] {
			t.Errorf("%+v: %q and %q", values, got[0], got[1])
		}
	}
	for _, source := range []string{
		"{{ if and .Keywords .True) }}{{ end }}",
		"{{ if eq .Keywords .True) }}{{ end }}",
		"{{ if and .Keywords (eq .Keywords .True))) }}{{ end }}",
		"{{ if and .Keywords (eq .Keywords .True) ) }}{{ end }}",
		`{{ if and .Keywords (eq .Keywords "x")) }}{{ end }}`,
		"{{ and .Keywords (eq .Keywords .True)) }}",
	} {
		if _, err := Compile(source); err == nil {
			t.Errorf("%q compiled", source)
		}
	}
}

func TestDownloadPathAndQuery(t *testing.T) {
	tmpl, err := Compile("{{ .DownloadUri.PathAndQuery }}")
	if err != nil {
		t.Fatal(err)
	}
	for uri, want := range map[string]string{
		"https://fixture.invalid":                "/",
		"https://fixture.invalid/a%20b?id=1&x=2": "/a%20b?id=1&x=2",
		"https://fixture.invalid/a?#frag":        "/a?",
	} {
		if got, err := tmpl.Render(SearchValues{DownloadURI: uri}); err != nil || got != want {
			t.Errorf("%q: %q, %v; want %q", uri, got, err, want)
		}
	}
}
