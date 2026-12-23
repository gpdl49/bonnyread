package requestapi_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"gopkg.in/yaml.v3"

	"github.com/gpdl49/bonnyread/api/openapi"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
)

// stagedCall is one valid call of each staged operation, so that only the
// credential decides the answer.
var stagedCalls = map[string]struct{ method, path, body string }{
	"createUserRequest":         {"POST", "/api/v1/requests", `{"target":{"entityId":"1"},"slotId":"tv-hd","preset":"all","searchOnFulfil":false}`},
	"listUserRequests":          {"GET", "/api/v1/requests", ""},
	"getUserRequest":            {"GET", "/api/v1/requests/1", ""},
	"approveUserRequest":        {"POST", "/api/v1/requests/1/approve", ""},
	"retryUserRequest":          {"POST", "/api/v1/requests/1/retry", ""},
	"declineUserRequest":        {"POST", "/api/v1/requests/1/decline", `{"declineReason":"Other edition"}`},
	"withdrawUserRequest":       {"POST", "/api/v1/requests/1/withdraw", ""},
	"getMyRequestQuota":         {"GET", "/api/v1/users/me/quota", ""},
	"getUserRequestQuota":       {"GET", "/api/v1/users/00000000-0000-0000-0000-000000000001/quota", ""},
	"getRequestQuotaDefault":    {"GET", "/api/v1/request-quota-defaults/global/tv", ""},
	"putRequestQuotaDefault":    {"PUT", "/api/v1/request-quota-defaults/global/tv", `{"days":7,"limit":1}`},
	"deleteRequestQuotaDefault": {"DELETE", "/api/v1/request-quota-defaults/global/tv", ""},
	"getUserQuotaOverride":      {"GET", "/api/v1/users/00000000-0000-0000-0000-000000000001/quota-overrides/tv", ""},
	"putUserQuotaOverride":      {"PUT", "/api/v1/users/00000000-0000-0000-0000-000000000001/quota-overrides/tv", `{"days":7,"limit":1}`},
	"deleteUserQuotaOverride":   {"DELETE", "/api/v1/users/00000000-0000-0000-0000-000000000001/quota-overrides/tv", ""},
	"getSlotRequestRights":      {"GET", "/api/v1/slot-definitions/tv-hd/request-rights", ""},
	"putSlotRequestRights":      {"PUT", "/api/v1/slot-definitions/tv-hd/request-rights", `{"requestableBy":[],"autoApproveFor":null}`},
	"searchRequestableTV":       {"GET", "/api/v1/discover/tv/search?q=series", ""},
	"getTVRequestTarget":        {"GET", "/api/v1/discover/tv/7000/request-target?slotId=tv-hd", ""},
}

// The staged server serves exactly the joined contract, under the same
// credential and permission rules as the published one, and adds the request
// event to the notification catalogs. The shipped handler over the same
// instance has none of it.
func TestStagedSurfaceOverHTTP(t *testing.T) {
	s := newRequestServer(t, store.DatabaseConfig{})
	owner := s.login("owner")
	spec, err := openapi3.NewLoader().LoadFromData(s.send(owner, "GET", "/api/v1/openapi.json", "").body)
	s.must(err)
	s.spec = spec

	// Every joined operation is served as written, with its permission and scope.
	var joined struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	s.must(yaml.Unmarshal(openapi.Staged, &joined))
	var operations []string
	for path, item := range joined.Paths {
		for method, raw := range item {
			op, ok := raw.(map[string]any)
			if !ok || method == "parameters" {
				continue
			}
			id := op["operationId"].(string)
			operations = append(operations, id)
			served := spec.Paths.Value(path).GetOperation(strings.ToUpper(method))
			if served == nil || served.OperationID != id || served.Extensions["x-permission"] != op["x-permission"] ||
				!reflect.DeepEqual(normalize(served.Extensions["x-scope"]), normalize(op["x-scope"])) {
				t.Fatalf("%s %s is not served as joined", method, path)
			}
			if _, ok := stagedCalls[id]; !ok {
				t.Fatalf("no authorization case for %s", id)
			}
		}
	}
	if len(operations) != len(stagedCalls) {
		t.Fatalf("joined operations %v, want %d", operations, len(stagedCalls))
	}

	// Credentials and permissions come before any staged handler.
	alice := s.user(owner, "alice", "requester", "")
	metrics := s.apiKey(owner, `"metrics:read"`)
	for id, call := range stagedCalls {
		s.fails(s.send(caller{}, call.method, call.path, call.body), 401, "unauthenticated")
		if call.method != http.MethodGet {
			s.fails(s.send(alice, call.method, call.path, call.body, "Origin", "http://attacker.example"), 403, "csrf_rejected")
		}
		res := s.send(metrics, call.method, call.path, call.body)
		if id == "getMyRequestQuota" {
			if res.StatusCode != 200 {
				t.Fatalf("%s: %d %s", id, res.StatusCode, res.body)
			}
			continue
		}
		s.fails(res, 403, "forbidden")
	}
	if s.count("SELECT COUNT(*) FROM user_requests") != 0 {
		t.Fatal("a refused call stored a request")
	}

	// The staged catalogs list the request event, and the reply matches the
	// served document, which also defines its data schema.
	const staged = "request.fulfilment_failed"
	var events gen.NotificationEventTypeList
	s.servedJSON(owner, "/api/v1/notification-event-types", &events)
	event := slices.IndexFunc(events.Items, func(e gen.NotificationEventType) bool { return string(e.Id) == staged })
	if event < 0 || events.Items[event].Audience != "media" || events.Items[event].DataSchema != "#/components/schemas/NotificationRequestFulfilmentData" ||
		spec.Components.Schemas["NotificationRequestFulfilmentData"] == nil {
		t.Fatalf("staged event catalog: %+v", events.Items)
	}
	var templates gen.NotificationTemplateCatalog
	s.servedJSON(owner, "/api/v1/notification-templates", &templates)
	template := slices.IndexFunc(templates.Items, func(e gen.NotificationTemplateDefault) bool { return e.EventType == staged })
	if template < 0 || len(templates.Items[template].Variables) == 0 || !slices.ContainsFunc(templates.Items[template].Variables,
		func(v gen.NotificationTemplateVariable) bool { return strings.HasPrefix(v.Name, "data.") }) {
		t.Fatalf("staged template catalog: %+v", templates.Items)
	}
	// The catalogs keep their published permission, and overrides of a staged
	// type stay unsupported.
	s.fails(s.send(alice, "GET", "/api/v1/notification-event-types", ""), 403, "forbidden")
	s.fails(s.send(alice, "GET", "/api/v1/notification-templates", ""), 403, "forbidden")
	s.fails(s.send(owner, "POST", "/api/v1/notification-templates/preview", `{"eventType":"`+staged+`","subject":"x","text":"x"}`), 422, "template_invalid")

	// The shipped handler lists neither, publishes no staged schema and serves
	// no staged operation.
	shipped, err := httpapi.New(s.core, s.http.URL)
	s.must(err)
	callShipped := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Origin", s.http.URL)
		r.AddCookie(&http.Cookie{Name: "bonnyread_session", Value: owner.cookie})
		w := httptest.NewRecorder()
		shipped.ServeHTTP(w, r)
		return w
	}
	for _, path := range []string{"/api/v1/notification-event-types", "/api/v1/notification-templates"} {
		if w := callShipped("GET", path); w.Code != 200 || strings.Contains(w.Body.String(), staged) {
			t.Fatalf("shipped %s: %d %s", path, w.Code, w.Body)
		}
	}
	document := callShipped("GET", "/api/v1/openapi.json").Body.String()
	for _, name := range []string{staged, "NotificationRequestFulfilmentData", "x-enum-extensions", "/api/v1/requests", "/api/v1/discover/"} {
		if strings.Contains(document, name) {
			t.Fatalf("the shipped document mentions %s", name)
		}
	}
	for id, call := range stagedCalls {
		if w := callShipped(call.method, strings.Split(call.path, "?")[0]); w.Code != 404 {
			t.Fatalf("the shipped server answers %s with %d", id, w.Code)
		}
	}
}

// servedJSON reads a published operation on the staged server and checks the
// reply against the served document.
func (s *requestServer) servedJSON(who caller, path string, out any) {
	s.Helper()
	res := s.send(who, "GET", path, "")
	item := s.spec.Paths.Value(path)
	r := httptest.NewRequest("GET", path, nil)
	input := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: r,
			Route: &routers.Route{Spec: s.spec, Path: path, PathItem: item, Method: "GET", Operation: item.Get}},
		Status: res.StatusCode, Header: res.Header, Body: io.NopCloser(bytes.NewReader(res.body)),
	}
	if res.StatusCode != 200 {
		s.Fatalf("%s: %d %s", path, res.StatusCode, res.body)
	}
	if err := openapi3filter.ValidateResponse(s.Context(), input); err != nil {
		s.Fatalf("%s does not match the served document: %v", path, err)
	}
	s.must(json.Unmarshal(res.body, out))
}

// normalize makes YAML and JSON decodings of an extension comparable.
func normalize(v any) any {
	raw, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}
