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
		{"{{}}", ErrAction}, {"{{if .Keywords}}", ErrAction}, {"{{.Query.}}", ErrAction},
		{"{{.Query.Name | escape}}", ErrAction}, {`{{join .Categories "," extra}}`, ErrAction},
		{`{{join .Categories "\n"}}`, ErrAction}, {"{{.Config.secret}}", ErrAction},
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
