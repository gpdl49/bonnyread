package openapi

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const publishLive = `openapi: 3.1.0
info: {title: Live, version: '1'}
security: [{session: []}]
paths: {/a: {}}
components:
  schemas:
    E: {type: string, enum: [x], x-enum-varnames: [X]}
`

func TestPublishMergesTheRequestDocument(t *testing.T) {
	draft := `openapi: 3.1.0
info: {title: Draft, version: '1'}
security: [{session: []}]
x-enum-extensions: {'#/components/schemas/E': [{value: y, varname: Y}]}
paths: {/b: {get: {responses: {default: {$ref: 'first-live.yaml#/components/responses/P'}}}}}
webhooks: {w: {}}
components: {schemas: {E: {$ref: '#/components/schemas/E'}, F: {type: integer}}}
`
	out, err := Publish([]byte(publishLive), []byte(draft))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	paths, schemas := doc["paths"].(map[string]any), doc["components"].(map[string]any)["schemas"].(map[string]any)
	e := schemas["E"].(map[string]any)
	if doc["info"].(map[string]any)["title"] != "Live" || paths["/a"] == nil || paths["/b"] == nil || doc["webhooks"].(map[string]any)["w"] == nil ||
		schemas["F"] == nil || len(e["enum"].([]any)) != 2 || e["x-enum-varnames"].([]any)[1] != "Y" || doc[EnumExtensions] != nil ||
		strings.Contains(string(out), "first-live.yaml#") {
		t.Fatalf("published:\n%s", out)
	}
}

func TestPublishRefusesConflicts(t *testing.T) {
	const head = "openapi: 3.1.0\ninfo: {title: D, version: '1'}\nsecurity: [{session: []}]\n"
	for name, tc := range map[string]struct{ draft, want string }{
		"path":      {head + "paths: {/a: {}}", `paths "/a" is already published`},
		"component": {head + "components: {schemas: {E: {type: integer}}}", `schemas "E" is already published`},
		"enum":      {head + "x-enum-extensions: {'#/components/schemas/E': [{value: x, varname: X2}]}", `already lists "x"`},
		"not enum":  {head + "x-enum-extensions: {'#/components/schemas/Missing': [{value: z, varname: Z}]}", "is not a published enum"},
		"security":  {"openapi: 3.1.0\ninfo: {title: D, version: '1'}\nsecurity: []", "another security"},
	} {
		if _, err := Publish([]byte(publishLive), []byte(tc.draft)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
