package requestcontract

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/legacy"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

func planned(t *testing.T) *openapi3.T {
	t.Helper()
	loader := openapi3.NewLoader()
	loader.IsExternalRefsAllowed = true
	doc, err := loader.LoadFromFile("../../../api/openapi/p1-requests.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestRequestOperations(t *testing.T) {
	const base = "/api/v1/requests"
	doc := planned(t)
	live, err := gen.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	for path := range live.Paths.Map() {
		if path == base || strings.HasPrefix(path, base+"/") {
			t.Fatalf("request path exposed in first-live: %s", path)
		}
	}
	permissions := map[string]string{
		"listUserRequests": "request:read", "getUserRequest": "request:read",
		"createUserRequest": "request:create", "approveUserRequest": "request:approve",
		"declineUserRequest": "request:approve", "withdrawUserRequest": "request:update",
		"retryUserRequest": "request:approve",
	}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			perm, ok := permissions[op.OperationID]
			if !ok || op.Extensions["x-permission"] != perm {
				t.Fatalf("%s %s: %s permission", method, path, op.OperationID)
			}
			delete(permissions, op.OperationID)
			scope := map[string]any{"kind": "request.mediaKind", "library": "request.libraryGroups", "ownerId": "request.requestedBy"}
			if op.OperationID == "createUserRequest" {
				scope = map[string]any{"kind": "target.mediaKind", "library": "target.libraryGroups", "ownerId": "principal.userId"}
			}
			if !reflect.DeepEqual(op.Extensions["x-scope"], scope) || op.Security != nil || len(doc.Security) != 3 {
				t.Fatalf("scope or credentials on %s: %+v", op.OperationID, op.Extensions)
			}
			if method == http.MethodPost {
				key := op.Parameters.GetByInAndName("header", "Idempotency-Key")
				if key == nil || !key.Required || op.Extensions["x-idempotent-required"] != true {
					t.Fatalf("%s: missing required submission key", op.OperationID)
				}
				if path != base {
					// The handler reports a missing version as 428.
					version := op.Parameters.GetByInAndName("header", "If-Match")
					if version == nil || version.Required || op.Responses.Status(412).Value.Headers["ETag"] == nil || op.Responses.Status(428) == nil {
						t.Fatalf("%s: missing version contract", op.OperationID)
					}
				}
			}
		}
	}
	if len(permissions) != 0 {
		t.Fatalf("missing operations: %v", permissions)
	}
}

func TestRequestWireValidation(t *testing.T) {
	router, err := legacy.NewRouter(planned(t))
	if err != nil {
		t.Fatal(err)
	}
	const base = "/api/v1/requests"
	const create = `{"target":{"entityId":"12","childEntityIds":["13"]},"slotId":"hd","includeSpecials":true}`
	for _, tc := range []struct {
		name, method, path, body string
		key, version, valid      bool
	}{
		{"entity", "POST", base, create, true, false, true},
		{"item", "POST", base, `{"target":{"itemId":"12"},"slotId":"hd"}`, true, false, true},
		{"key", "POST", base, create, false, false, false},
		{"spoofed owner", "POST", base, strings.Replace(create, "{", `{"requestedBy":"other",`, 1), true, false, false},
		{"caller quota units", "POST", base, strings.Replace(create, "{", `{"quotaUnits":0,`, 1), true, false, false},
		{"both targets", "POST", base, `{"target":{"entityId":"1","itemId":"2"},"slotId":"hd"}`, true, false, false},
		{"scoped item", "POST", base, `{"target":{"itemId":"1","childEntityIds":["2"]},"slotId":"hd"}`, true, false, false},
		{"approve", "POST", base + "/8/approve", `{"slotId":"hd","bypassQuota":true}`, true, true, true},
		{"version left to the handler", "POST", base + "/8/approve", "", true, false, true},
		{"explicit fulfilment", "POST", base, strings.Replace(create, "{", `{"preset":"all","searchOnFulfil":false,`, 1), true, false, true},
		{"unknown preset", "POST", base, strings.Replace(create, "{", `{"preset":"future",`, 1), true, false, false},
		{"longest reason", "POST", base + "/8/decline", `{"declineReason":"` + strings.Repeat("界", 512) + `"}`, true, true, true},
		{"reason too long", "POST", base + "/8/decline", `{"declineReason":"` + strings.Repeat("界", 513) + `"}`, true, true, false},
		{"decline", "POST", base + "/8/decline", `{"declineReason":"Other edition"}`, true, true, true},
		{"withdraw", "POST", base + "/8/withdraw", "", true, true, true},
		{"read", "GET", base + "/8", "", false, false, true},
		{"invalid id", "GET", base + "/0", "", false, false, false},
		{"page", "GET", base + "?limit=500&cursor=next&include=totalCount", "", false, false, true},
		{"invalid page", "GET", base + "?limit=501", "", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				r.Header.Set("Content-Type", "application/json")
			}
			if tc.key {
				r.Header.Set("Idempotency-Key", "submission")
			}
			if tc.version {
				r.Header.Set("If-Match", `"2"`)
			}
			route, params, err := router.FindRoute(r)
			if err != nil {
				t.Fatal(err)
			}
			err = openapi3filter.ValidateRequest(t.Context(), &openapi3filter.RequestValidationInput{Request: r, PathParams: params, Route: route, Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc}})
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v: %v", tc.valid, err)
			}
		})
	}
}

func TestRequestDenialAndPageSchemas(t *testing.T) {
	doc := planned(t)
	denied := doc.Paths.Find("/api/v1/requests").Post.Responses.Status(403).Value.Content.Get("application/problem+json").Schema
	conflict := doc.Paths.Find("/api/v1/requests").Post.Responses.Status(409).Value.Content.Get("application/problem+json").Schema
	page := doc.Components.Schemas["RequestPage"]
	for _, tc := range []struct {
		schema *openapi3.SchemaRef
		body   string
		valid  bool
	}{
		{denied, `{"type":"urn:denied","title":"Denied","detail":"slot","status":403,"instance":"r","code":"slot_not_requestable"}`, true},
		{denied, `{"type":"urn:quota","title":"Quota","detail":"full","status":403,"instance":"r","code":"quota_exceeded","limit":1,"used":1,"remaining":0,"resetsAt":"2026-12-01T00:00:00Z"}`, true},
		{denied, `{"type":"urn:quota","title":"Quota","detail":"full","status":403,"instance":"r","code":"quota_exceeded"}`, false},
		{denied, `{"type":"urn:quota","title":"Quota","detail":"full","status":403,"instance":"r","code":"quota_exceeded","limit":10,"used":0,"remaining":10,"resetsAt":null}`, true},
		{conflict, `{"type":"urn:conflict","title":"Conflict","detail":"state","status":409,"instance":"r","code":"conflict"}`, true},
		{conflict, `{"type":"urn:overlap","title":"Conflict","detail":"overlap","status":409,"instance":"r","code":"request_overlap","requestIds":["4"]}`, true},
		{conflict, `{"type":"urn:overlap","title":"Conflict","detail":"overlap","status":409,"instance":"r","code":"request_overlap","requestIds":[]}`, true},
		{conflict, `{"type":"urn:overlap","title":"Conflict","detail":"overlap","status":409,"instance":"r","code":"request_overlap"}`, false},
		{page, `{"items":[],"nextCursor":null}`, true},
		{page, `{"items":[]}`, false},
	} {
		var value any
		if err := json.Unmarshal([]byte(tc.body), &value); err != nil {
			t.Fatal(err)
		}
		if err := tc.schema.Value.VisitJSON(value); (err == nil) != tc.valid {
			t.Errorf("%s: %v", tc.body, err)
		}
	}
}
