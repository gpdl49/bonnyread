package stagedcontract

import (
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

func TestDiscoveryOperations(t *testing.T) {
	loader := openapi3.NewLoader()
	loader.IsExternalRefsAllowed = true
	doc, err := loader.LoadFromFile("../../../api/openapi/p1-request-discovery.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.Validate(t.Context()); err != nil {
		t.Fatal(err)
	}
	live, err := gen.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	for path := range live.Paths.Map() {
		if strings.HasPrefix(path, "/api/v1/discover/") {
			t.Fatalf("discovery path exposed in first-live: %s", path)
		}
	}
	// Operation ID → media kind of its x-scope.
	want := map[string]string{"searchRequestableTV": "tv", "getTVRequestTarget": "tv",
		"listMovieDiscovery": "movie", "listTVDiscovery": "tv", "discoverMovies": "movie", "discoverTV": "tv",
		"listRelatedMovies": "movie", "listRelatedTV": "tv"}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			if want[op.OperationID] == "" || method != "GET" || op.Extensions["x-permission"] != "discover:read" || op.Security != nil {
				t.Fatalf("%s %s: %s", method, path, op.OperationID)
			}
			if scope, _ := op.Extensions["x-scope"].(map[string]any); len(scope) != 1 || scope["kind"] != want[op.OperationID] {
				t.Fatalf("%s scope: %v", op.OperationID, op.Extensions["x-scope"])
			}
			delete(want, op.OperationID)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing operations: %v", want)
	}
	// Results never carry library status, and a target only catalog IDs.
	result := doc.Components.Schemas["TVDiscoveryResult"].Value
	if len(result.Properties) != 3 || result.AdditionalProperties.Has == nil || *result.AdditionalProperties.Has {
		t.Fatalf("discovery result: %v", result.Properties)
	}
}
