package httpapi

import (
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/api/openapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

func TestDraftContractsExtendTheLiveOne(t *testing.T) {
	live, err := gen.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	merged, err := extendSpec([]Contract{{Document: openapi.Requests}, {Document: openapi.RequestQuotas}})
	if err != nil {
		t.Fatal(err)
	}
	if err := merged.Validate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, want := merged.Paths.Len(), live.Paths.Len()+8; got != want {
		t.Fatalf("%d paths, want %d", got, want)
	}
	// The movie search target keeps its looser ID; a request's needs a catalog ID.
	item := func(name string) error {
		return merged.Components.Schemas[name].Value.VisitJSON(map[string]any{"itemId": "movie-1"})
	}
	if item("ItemTarget") != nil || item("RequestItemTarget") == nil {
		t.Fatalf("item targets: %v, %v", item("ItemTarget"), item("RequestItemTarget"))
	}

	const head = "openapi: 3.1.0\nsecurity: [{session: []}, {bearer: []}, {apiKey: []}]\n"
	for name, tc := range map[string]struct{ document, want string }{
		"schema":   {head + "components: {schemas: {ItemTarget: {type: object}}}", `schemas "ItemTarget" is already published`},
		"alias":    {head + "components: {schemas: {ItemTarget: {$ref: 'first-live.yaml#/components/schemas/Item'}}}", `schemas "ItemTarget" is already published`},
		"path":     {head + "paths: {/api/v1/searches: {}}", `paths "/api/v1/searches" is already published`},
		"dangling": {head + "components: {schemas: {Draft: {$ref: 'first-live.yaml#/components/schemas/Missing'}}}", "Missing"},
		"security": {"openapi: 3.1.0\nsecurity: []", "default security"},
	} {
		if _, err := extendSpec([]Contract{{Document: []byte(tc.document)}}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
