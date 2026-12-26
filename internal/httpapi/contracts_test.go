package httpapi

import (
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/gpdl49/bonnyread/api/openapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

func TestFirstLiveAuthenticationContract(t *testing.T) {
	spec, err := gen.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	// API-006 allows these operations in the current contract. Adding a
	// public operation requires adding it here (E1.7, IAM-001).
	wantPublic := []string{
		"GET /api/v1/auth/oidc/{slug}/callback",
		"GET /api/v1/auth/oidc/{slug}/start",
		"GET /api/v1/meta",
		"GET /livez",
		"GET /readyz",
		"POST /api/v1/auth/login",
		"POST /api/v1/auth/login/totp",
		"POST /api/v1/auth/media-server/{serverId}",
		"POST /api/v1/auth/native/exchange",
		"POST /api/v1/pairing/claim",
		"POST /api/v1/setup/claim",
		"POST /api/v1/setup/complete",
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
	merged, err := extendSpec([]Contract{{Document: openapi.Staged}})
	if err != nil {
		t.Fatal(err)
	}
	if err := merged.Validate(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Requests (6), quota reads (2), policy (3), discovery (8) and issues (5).
	if got, want := merged.Paths.Len(), live.Paths.Len()+24; got != want {
		t.Fatalf("%d paths, want %d", got, want)
	}
	// The staged catalog lists the request event; the published one does not.
	const staged = "request.fulfilment_failed"
	eventID := func(doc *openapi3.T) *openapi3.Schema {
		return doc.Components.Schemas["NotificationEventType"].Value.Properties["id"].Value
	}
	if !slices.Contains(eventID(merged).Enum, any(staged)) || slices.Contains(eventID(live).Enum, any(staged)) {
		t.Fatalf("event enum: staged %v, published %v", eventID(merged).Enum, eventID(live).Enum)
	}
	if names := eventID(merged).Extensions["x-enum-varnames"].([]any); len(names) != len(eventID(merged).Enum) ||
		!slices.Contains(names, any("NotificationEventRequestFulfilmentFailed")) || names[len(names)-1] != "NotificationEventRequestWithdrawn" {
		t.Fatalf("event varnames: %v", names)
	}
	if merged.Components.Schemas["NotificationRequestFulfilmentData"] == nil || live.Components.Schemas["NotificationRequestFulfilmentData"] != nil {
		t.Fatal("the request event data schema must be staged only")
	}
	if _, leaked := merged.Extensions["x-enum-extensions"]; leaked {
		t.Fatal("the served document repeats the enum extensions")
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
		"not enum": {head + "x-enum-extensions: {'#/components/schemas/ItemTarget': [{value: x, varname: X}]}", "is not a published enum"},
		"missing":  {head + "x-enum-extensions: {'#/components/schemas/Missing/properties/id': [{value: x, varname: X}]}", "is not a published enum"},
		"listed": {head + "x-enum-extensions: {'#/components/schemas/NotificationEventType/properties/id': [{value: job.failed, varname: X}]}",
			`already lists "job.failed"`},
		"varname": {head + "x-enum-extensions: {'#/components/schemas/NotificationEventType/properties/id': [{value: x}]}", "a value and a varname"},
		"empty":   {head + "x-enum-extensions: {'#/components/schemas/NotificationEventType/properties/id': []}", "adds no values"},
	} {
		if _, err := extendSpec([]Contract{{Document: []byte(tc.document)}}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
