package httpapi

import (
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/api/openapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

func TestFirstLiveAuthenticationContract(t *testing.T) {
	spec, err := gen.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	// API-006 allows these five operations in the current contract.
	wantPublic := []string{
		"GET /api/v1/meta",
		"GET /livez",
		"GET /readyz",
		"POST /api/v1/auth/login",
		"POST /api/v1/auth/login/totp",
	}
	var public []string
	for path, item := range spec.Paths.Map() {
		for method, operation := range item.Operations() {
			route := method + " " + path
			permission, err := operationPermission(operation)
			if err != nil {
				t.Errorf("%s: %v", route, err)
				continue
			}
			if permission == PermissionPublic {
				public = append(public, route)
				continue
			}
			security := spec.Security
			if operation.Security != nil {
				security = *operation.Security
			}
			if len(security) == 0 {
				t.Errorf("%s requires %q but has no security requirements", route, permission)
			}
			for _, requirement := range security {
				if len(requirement) == 0 {
					t.Errorf("%s allows an anonymous security alternative", route)
				}
				for scheme := range requirement {
					switch scheme {
					case "session", "bearer", "apiKey":
					default:
						t.Errorf("%s uses unsupported credential scheme %q", route, scheme)
					}
				}
			}
		}
	}
	slices.Sort(public)
	if !slices.Equal(public, wantPublic) {
		t.Fatalf("public operations = %v, want %v", public, wantPublic)
	}
}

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
