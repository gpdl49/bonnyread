package cardigann

import (
	"errors"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

func TestReplacement(t *testing.T) {
	for _, tc := range []struct {
		name, source, input, want string
	}{
		{"case and Unicode block", `{{re_replace .Keywords "(?<letter>\p{IsGreek})A" "${letter}-$&-$$"}}`, "βA βa", "β-βA-$ βa"},
		{"sparse capture", `{{re_replace .Keywords "(?<12>β)" "$12"}}`, "AβB", "AβB"},
		{"escaped regex quote", `{{re_replace .Keywords "\"" "+"}}`, `x"y`, "x+y"},
		{"zero width", `{{re_replace .Keywords "(?=β)" "-"}}`, "αββ", "α-β-β"},
		{"short circuit", `{{or .True (re_replace .Keywords "." "")}}`, strings.Repeat("x", MaxOutputBytes+1), "True"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := Compile(tc.source)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := tmpl.Render(SearchValues{Keywords: tc.input}); got != tc.want || err != nil {
				t.Fatalf("render = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestReplacementErrors(t *testing.T) {
	for _, source := range []string{
		`{{if .False}}{{re_replace .Keywords "(" "sensitive"}}{{end}}`,
		`{{re_replace .Keywords "\p{IsNoSuchBlock}" "x"}}`,
	} {
		if _, err := Compile(source); err != ErrRegex {
			t.Fatalf("compile error = %v; want %v", err, ErrRegex)
		}
	}
	for _, tc := range []struct {
		name, action, input string
		err                 error
	}{
		{"input cap", `{{re_replace .Keywords "." ""}}`, strings.Repeat("x", MaxOutputBytes+1), ErrLimit},
		{"match cap", `{{re_replace .Keywords "." ""}}`, strings.Repeat("x", 2048), ErrLimit},
		{"output cap", `{{re_replace .Keywords "(.)" "$_$_"}}`, strings.Repeat("x", MaxOutputBytes), ErrLimit},
		{"timeout after successful match", `{{re_replace .Keywords "^ok|(?:a|aa)+$" ""}}`, "ok" + strings.Repeat("a", 4096) + "!", dotnetregex.ErrTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := Compile("prefix" + tc.action)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := tmpl.Render(SearchValues{Keywords: tc.input}); got != "" || !errors.Is(err, tc.err) {
				t.Fatalf("render output length = %d, error = %v; want empty output and %v", len(got), err, tc.err)
			}
		})
	}
}

func TestDownloadURI(t *testing.T) {
	tmpl, err := Compile(`uri={{.DownloadUri.AbsoluteUri}} path={{.DownloadUri.AbsolutePath}} pq={{.DownloadUri.PathAndQuery}} id={{.DownloadUri.Query.id}} absent={{.DownloadUri.Query.none}}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		uri, want string
		err       error
	}{
		{"https://fixture.invalid/archive/a%2Fb?id=blue+sky&id=second", "uri=https://fixture.invalid/archive/a%2Fb?id=blue+sky&id=second path=/archive/a%2Fb pq=/archive/a%2Fb?id=blue+sky&id=second id=blue sky absent=", nil},
		{"https://fixture.invalid", "uri=https://fixture.invalid/ path=/ pq=/ id= absent=", nil},
		// An empty query keeps its "?", like .NET Uri.PathAndQuery.
		{"https://fixture.invalid/a?#frag", "uri=https://fixture.invalid/a?#frag path=/a pq=/a? id= absent=", nil},
		{"", "uri= path= pq= id= absent=", nil},
		{"//fixture.invalid", "", ErrDownloadURI},
		{"https://fixture.invalid/?id=%z", "", ErrDownloadURI},
		{strings.Repeat("x", MaxOutputBytes+1), "", ErrLimit},
	} {
		if got, err := tmpl.Render(SearchValues{DownloadURI: tc.uri}); got != tc.want || err != tc.err {
			t.Fatalf("render = %q, %v; want %q, %v", got, err, tc.want, tc.err)
		}
	}
}

func TestUnmatchedConditionParenthesis(t *testing.T) {
	for _, source := range []string{
		`{{if or (.Keywords) (eq .Query.Type "movie"))}}matched{{end}}`,
		`{{if and (.Keywords) (eq .Config.a .False)}})}}`,
		`{{ .Keywords) }}`,
	} {
		if _, err := Compile(source); err == nil {
			t.Errorf("compile %q succeeded; want an error", source)
		}
	}
	// One unmatched ")" after a variable operand is absorbed, as the 1337x
	// paths written "(eq .Config.disablesort .False))" need.
	tmpl, err := Compile(`{{if and (.Keywords) (eq .Config.disablesort .False)) }}sort{{else}}plain{{end}}`)
	if err != nil {
		t.Fatal(err)
	}
	balanced, err := Compile(`{{if and (.Keywords) (eq .Config.disablesort .False) }}sort{{else}}plain{{end}}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []SearchValues{
		{Keywords: "dune", Config: map[string]string{"disablesort": ""}},
		{Keywords: "dune", Config: map[string]string{"disablesort": "True"}},
		{Config: map[string]string{"disablesort": ""}},
	} {
		got, err := tmpl.Render(v)
		want, wantErr := balanced.Render(v)
		if got != want || err != wantErr {
			t.Errorf("render %+v = %q, %v; want %q, %v", v, got, err, want, wantErr)
		}
	}
	if got, _ := tmpl.Render(SearchValues{Keywords: "dune", Config: map[string]string{}}); got != "sort" {
		t.Errorf("render = %q; want sort", got)
	}
	for _, source := range []string{`{{ eq .Keywords .Config.a) }}`, `{{if and .Keywords) .Config.a}}x{{end}}`} {
		if _, err := Compile(source); err != nil {
			t.Errorf("compile %q with an absorbed parenthesis: %v", source, err)
		}
	}
}
