package api

import (
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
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
					case "session", "plainSession", "bearer", "apiKey":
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

func TestContractCarriesTheRequestOperations(t *testing.T) {
	spec, err := gen.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	// Requests, quota reads, policy, discovery and issues are served through
	// NewWithOperations (internal/api/requestadapter), not by this package.
	var others []string
	for _, item := range spec.Paths.Map() {
		for _, operation := range item.Operations() {
			if !servesOperationID(operation.OperationID) {
				others = append(others, operation.OperationID)
			}
		}
	}
	slices.Sort(others)
	for _, id := range []string{"createUserRequest", "getMyRequestQuota", "discoverTV", "createIssue"} {
		if _, found := slices.BinarySearch(others, id); !found {
			t.Errorf("%s is missing or served here; others: %v", id, others)
		}
	}
	// The notification catalog enum keeps its Go names aligned with its values.
	event := spec.Components.Schemas["NotificationEventType"].Value.Properties["id"].Value
	names := event.Extensions["x-enum-varnames"].([]any)
	at := func(value, name string) bool {
		i := slices.Index(event.Enum, any(value))
		return i >= 0 && i < len(names) && names[i] == name
	}
	if len(names) != len(event.Enum) || !at("request.fulfilment_failed", "NotificationEventRequestFulfilmentFailed") ||
		!at("request.withdrawn", "NotificationEventRequestWithdrawn") || !at("import.completed", "NotificationEventImportCompleted") {
		t.Fatalf("event enum %v, varnames %v", event.Enum, names)
	}
	// The movie search target keeps its looser ID; a request's needs a catalog ID.
	item := func(name string) error {
		return spec.Components.Schemas[name].Value.VisitJSON(map[string]any{"itemId": "movie-1"})
	}
	if item("ItemTarget") != nil || item("RequestItemTarget") == nil {
		t.Fatalf("item targets: %v, %v", item("ItemTarget"), item("RequestItemTarget"))
	}
}
