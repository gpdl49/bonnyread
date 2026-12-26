package engine

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestFilterRegexValidation(t *testing.T) {
	const definition = `search:
  keywordsfilters:
    - {name: re_replace, args: ['(?<word>\p{IsBasicLatin}+)', '${word}']}
  preprocessingfilters:
    - {name: regexp, args: ['(?<=Fixture) [0-9]+']}
  rows:
    filters:
      - {name: andmatch, args: '['}
      - {name: regexp, args: '['}
  fields:
    title:
      filters:
        - {name: validate, args: '['}
        - {name: regexp, args: '['}
        - {name: regexp, args: '\p{IsSECRET_BLOCK}'}
        - {name: re_replace, args: [x, true]}
        - {name: regexp}
        - {name: regexp, args: 'OVERLONG'}
        - {name: re_replace, args: ['.', 'EXPANDING']}
download:
  selectors:
    - filters:
        - {name: regexp, args: x}
extension:
  filters:
    - {name: regexp, args: '['}
`
	schema, err := compileDefinitionSchema([]byte(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	data := strings.Replace(definition, "OVERLONG", strings.Repeat("x", maxFilterRegexArgBytes+1), 1)
	data = strings.Replace(data, "EXPANDING", strings.Repeat("x", maxFilterRegexArgBytes), 1)
	file, err := scanWithOptions("synthetic.yml", []byte(data), scanOptions{schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	r := report{Files: []fileResult{file}}
	if want := (filterRegexCounts{Regexp: 6, ReReplace: 3, Compiled: 4, Probed: 3}); *file.FilterRegex != want {
		t.Fatalf("counts = %+v, want %+v", file.FilterRegex, want)
	}
	issues := file.Validation
	wantCodes := []string{
		"filter-regex-invalid", "regex_unknown_block", "filter-regex-args",
		"filter-regex-args", "filter-regex-limit", "filter-regex-limit",
	}
	var codes []string
	for i, issue := range issues.Issues {
		codes = append(codes, issue.Kind)
		if issue.Line != 14+i || issue.Column == 0 || issue.Warning {
			t.Errorf("unexpected issue location or severity: %+v", issue)
		}
	}
	if issues.Errors != len(wantCodes) || !slices.Equal(codes, wantCodes) || r.failedFiles() != 1 {
		t.Fatalf("issues = %+v, want %v", issues, wantCodes)
	}
	report, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(report), "SECRET_BLOCK") {
		t.Fatal("diagnostics disclosed the pattern")
	}
}
