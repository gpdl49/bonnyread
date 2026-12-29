package engine

import (
	"errors"
	"net/url"
	"regexp"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
	"go.yaml.in/yaml/v4"
)

type renderResult struct {
	Rendered int
	Failures []templateFailure `json:",omitempty"`
}

type templateFailure struct {
	Line, Column int
	Stage, Kind  string
}

func (r report) failedFiles() int {
	count := len(r.RejectedYAML)
	for _, file := range r.Files {
		if (file.Validation != nil && (file.Validation.Errors > 0 || len(file.Failures) > 0)) ||
			(file.Render != nil && len(file.Render.Failures) > 0) ||
			(file.Fixtures != nil && (len(file.Fixtures.Failures) > 0 ||
				(file.Fixtures.Render != nil && len(file.Fixtures.Render.Failures) > 0))) {
			count++
		}
	}
	return count
}

func templateError(err error) string {
	switch {
	case errors.Is(err, cardigann.ErrLimit):
		return "limit"
	case errors.Is(err, cardigann.ErrSyntax):
		return "syntax"
	case errors.Is(err, cardigann.ErrRegex):
		return "invalid-regex"
	case errors.Is(err, dotnetregex.ErrTimeout):
		return "regex-timeout"
	case errors.Is(err, cardigann.ErrDownloadURI):
		return "invalid-download-uri"
	case errors.Is(err, cardigann.ErrAction):
		return "unsupported"
	default:
		return "unexpected"
	}
}

var contextReference = regexp.MustCompile(`\.(Query|Config|Result)\.([A-Za-z0-9_][A-Za-z0-9_-]*)`)

func (r *renderResult) check(node *yaml.Node, tmpl cardigann.Template) {
	empty := cardigann.SearchValues{Today: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)}
	populated := cardigann.SearchValues{
		Today:       time.Date(2026, time.June, 1, 0, 0, 0, 0, time.UTC),
		Keywords:    "Synthetic Fixture",
		Categories:  []string{"101", "202"},
		DownloadURI: "https://fixture.invalid/info/example?id=123",
		Query:       map[string]string{}, Config: map[string]string{}, Result: map[string]string{},
	}
	bindings := map[string]map[string]string{"Query": populated.Query, "Config": populated.Config, "Result": populated.Result}
	for _, ref := range contextReference.FindAllStringSubmatch(node.Value, -1) {
		bindings[ref[1]][ref[2]] = "fixture"
	}
	for _, scenario := range []struct {
		name   string
		values cardigann.SearchValues
	}{{"render-empty", empty}, {"render-populated", populated}} {
		if _, err := tmpl.Render(scenario.values); err != nil {
			r.Failures = append(r.Failures, templateFailure{node.Line, node.Column, scenario.name, templateError(err)})
			return
		}
	}
	r.Rendered++
}

// renderPath renders a search path, URL-escaping every substituted value in
// the site encoding, as Cardigann does. The sitelink setting is a URL prefix
// and stays verbatim.
func renderPath(source string, values cardigann.SearchValues, encoding string) (string, error) {
	t, err := cardigann.Compile(source)
	if err != nil {
		return "", err
	}
	sitelink := values.Config["sitelink"]
	return t.RenderEscaped(values, func(s string) string {
		if sitelink != "" && s == sitelink {
			return s
		}
		return url.QueryEscape(encodeText(encoding, s))
	})
}
