package requestapi_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"gopkg.in/yaml.v3"

	"github.com/gpdl49/bonnyread/api/openapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
)

// requestCalls is one valid call of each request operation, so that only the
// credential decides the answer.
var requestCalls = map[string]struct{ method, path, body string }{
	"createUserRequest":         {"POST", "/api/v1/requests", `{"target":{"entityId":"1"},"slotId":"tv-hd","preset":"all","searchOnFulfil":false}`},
	"listUserRequests":          {"GET", "/api/v1/requests", ""},
	"getUserRequest":            {"GET", "/api/v1/requests/1", ""},
	"approveUserRequest":        {"POST", "/api/v1/requests/1/approve", ""},
	"retryUserRequest":          {"POST", "/api/v1/requests/1/retry", ""},
	"declineUserRequest":        {"POST", "/api/v1/requests/1/decline", `{"declineReason":"Other edition"}`},
	"withdrawUserRequest":       {"POST", "/api/v1/requests/1/withdraw", ""},
	"createIssue":               {"POST", "/api/v1/issues", `{"titleId":"1","kind":"video","message":"x"}`},
	"listIssues":                {"GET", "/api/v1/issues", ""},
	"getIssue":                  {"GET", "/api/v1/issues/1", ""},
	"listIssueComments":         {"GET", "/api/v1/issues/1/comments", ""},
	"createIssueComment":        {"POST", "/api/v1/issues/1/comments", `{"message":"x"}`},
	"resolveIssue":              {"POST", "/api/v1/issues/1/resolve", ""},
	"reopenIssue":               {"POST", "/api/v1/issues/1/reopen", ""},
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
	"listMovieDiscovery":        {"GET", "/api/v1/discover/lists/movie/popular", ""},
	"listTVDiscovery":           {"GET", "/api/v1/discover/lists/tv/trending", ""},
	"discoverMovies":            {"GET", "/api/v1/discover/movie?genres=18", ""},
	"discoverTV":                {"GET", "/api/v1/discover/tv?networks=49", ""},
	"listRelatedMovies":         {"GET", "/api/v1/discover/movie/600/related/similar", ""},
	"listRelatedTV":             {"GET", "/api/v1/discover/tv/7000/related/recommendations", ""},
}

// The server that cmd/bonnyread composes serves exactly the published contract
// (api/openapi.yaml): every request operation as joined, under the same
// credential and permission rules as the first-live ones, and the request
// event in the notification catalogs.
func TestPublishedRequestSurfaceOverHTTP(t *testing.T) {
	s := newRequestServer(t, store.DatabaseConfig{})
	owner := s.login("owner")
	served := s.send(owner, "GET", "/api/v1/openapi.json", "")
	spec, err := openapi3.NewLoader().LoadFromData(served.body)
	s.must(err)
	s.spec = spec

	// The served document is the published file.
	file, err := os.ReadFile(filepath.Join("..", "..", "api", "openapi.yaml"))
	s.must(err)
	published, err := openapi3.NewLoader().LoadFromData(file)
	s.must(err)
	if got, want := canonical(t, spec), canonical(t, published); !reflect.DeepEqual(got, want) {
		t.Fatal("GET /api/v1/openapi.json differs from api/openapi.yaml: run ./scripts/check-api --write")
	}

	// Every joined operation is served as written, with its permission and scope.
	var joined struct {
		Paths    map[string]map[string]any `yaml:"paths"`
		Webhooks map[string]any            `yaml:"webhooks"`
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
			if _, ok := requestCalls[id]; !ok {
				t.Fatalf("no authorization case for %s", id)
			}
		}
	}
	if len(operations) != len(requestCalls) {
		t.Fatalf("joined operations %v, want %d", operations, len(requestCalls))
	}
	for name := range joined.Webhooks {
		if spec.Webhooks[name] == nil {
			t.Fatalf("webhook %s is not published", name)
		}
	}

	// The Owner reaches the handlers: reads answer and conform.
	for _, id := range []string{"listUserRequests", "getMyRequestQuota", "getRequestQuotaDefault", "getSlotRequestRights"} {
		call := requestCalls[id]
		if res := s.send(owner, call.method, call.path, call.body); res.StatusCode != 200 {
			t.Fatalf("Owner %s: %d %s", id, res.StatusCode, res.body)
		}
	}

	// Credentials and permissions come before any request handler.
	alice := s.user(owner, "alice", "requester", "")
	metrics := s.apiKey(owner, `"metrics:read"`)
	for id, call := range requestCalls {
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

	// Movie fulfilment is not part of the request workflow: a movie target fails
	// closed, and nothing is stored.
	s.exec(`INSERT INTO slot_definitions (id, created_at, updated_at, name, media_kind, quality_family, score_domain, discriminator, default_for_requests)
		VALUES ('films', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'Films', 'movie', 'video', 'movie', 'films', ?)`, false)
	var movie int64
	s.must(s.db.QueryRowContext(t.Context(), `INSERT INTO items (created_at, updated_at, kind, clean_title, title, sort_key)
		VALUES (CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'movie', 'synthetic', 'Synthetic', 1) RETURNING id`).Scan(&movie))
	movieRequest := fmt.Sprintf(`{"target":{"itemId":"%d"},"slotId":"films","preset":"all","searchOnFulfil":false}`, movie)
	// The Requester is refused at the slot, and the Owner, who passes every
	// right, at the target.
	audited := s.audits("ok") + s.audits("denied")
	s.fails(s.send(alice, "POST", "/api/v1/requests", movieRequest), 403, "slot_not_requestable")
	denied := s.audits("ok") + s.audits("denied")
	s.fails(s.send(owner, "POST", "/api/v1/requests", movieRequest), 422, "validation_failed")
	s.fails(s.send(owner, "POST", "/api/v1/requests", strings.Replace(movieRequest, `"slotId":"films"`, `"slotId":"tv-hd"`, 1)), 404, "not_found")
	if s.count("SELECT COUNT(*) FROM intents WHERE origin = 'user_request'") != 0 || denied != audited+1 || s.audits("ok")+s.audits("denied") != denied {
		t.Fatal("a refused movie request stored a request, or was audited other than as one slot denial")
	}

	// The catalogs list the request event, and the reply matches the served
	// document, which also defines its data schema.
	const event = "request.fulfilment_failed"
	var events gen.NotificationEventTypeList
	s.servedJSON(owner, "/api/v1/notification-event-types", &events)
	listed := slices.IndexFunc(events.Items, func(e gen.NotificationEventType) bool { return string(e.Id) == event })
	if listed < 0 || events.Items[listed].Audience != "media" || events.Items[listed].DataSchema != "#/components/schemas/NotificationRequestFulfilmentData" ||
		spec.Components.Schemas["NotificationRequestFulfilmentData"] == nil {
		t.Fatalf("event catalog: %+v", events.Items)
	}
	var templates gen.NotificationTemplateCatalog
	s.servedJSON(owner, "/api/v1/notification-templates", &templates)
	template := slices.IndexFunc(templates.Items, func(e gen.NotificationTemplateDefault) bool { return e.EventType == event })
	if template < 0 || len(templates.Items[template].Variables) == 0 || !slices.ContainsFunc(templates.Items[template].Variables,
		func(v gen.NotificationTemplateVariable) bool { return strings.HasPrefix(v.Name, "data.") }) {
		t.Fatalf("template catalog: %+v", templates.Items)
	}
	// The catalogs keep their first-live permission.
	s.fails(s.send(alice, "GET", "/api/v1/notification-event-types", ""), 403, "forbidden")
	s.fails(s.send(alice, "GET", "/api/v1/notification-templates", ""), 403, "forbidden")
}

// canonical is a document as plain JSON values, so that two loadings compare.
func canonical(t *testing.T, doc *openapi3.T) any {
	t.Helper()
	raw, err := doc.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// servedJSON reads an operation and checks the reply against the served
// document.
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
