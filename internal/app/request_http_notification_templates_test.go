package app_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

const (
	templatePreviewPath     = "/api/v1/notification-templates/preview"
	notificationTargetsPath = "/api/v1/notification-targets"
)

func TestStagedRequestNotificationTemplates(t *testing.T) {
	var database store.DatabaseConfig
	if os.Getenv("BONNYREAD_TEST_POSTGRES_DSN") != "" {
		database = store.PostgreSQL(storetest.PostgresDSN(t))
	}
	s := newRequestServer(t, database)
	owner := s.login("owner")
	readOnly := s.apiKey(owner, `"notification:read"`)
	template := `{"eventType":"` + contract.RequestFulfilmentFailed + `","subject":"Request {{data.requestId}}\r\n{{data.state}}","text":"{{subject.slot}}: {{data.reason}}","html":"<b>{{{data.reason}}}</b>"}`
	create := `{"driver":"email","name":"Request notifications","email":{"host":"smtp.example.invalid","security":"starttls","from":"sender@example.invalid","to":["receiver@example.invalid"]},"templates":[` + template + `],"subscriptions":[{"eventPattern":"request.*"}]}`
	patch := func(body string) string { return `{"templates":[` + body + `]}` }
	sendPatch := func(who caller, path, body, tag string) reply {
		return s.send(who, "PATCH", path, body, "If-Match", tag, "Content-Type", "application/merge-patch+json")
	}
	decode := func(res reply, status int, out any) {
		t.Helper()
		if res.StatusCode != status {
			t.Fatalf("got %d %s, want %d", res.StatusCode, res.body, status)
		}
		s.must(json.Unmarshal(res.body, out))
	}
	type fieldError struct{ Pointer, Code string }
	checkInvalid := func(res reply, fields ...fieldError) {
		t.Helper()
		s.fails(res, 422, "template_invalid")
		var p struct{ Errors []fieldError }
		s.must(json.Unmarshal(res.body, &p))
		if !reflect.DeepEqual(p.Errors, fields) {
			t.Fatalf("got %s, want field errors %+v", res.body, fields)
		}
	}

	s.fails(s.send(caller{}, "POST", templatePreviewPath, template), 401, "unauthenticated")
	s.fails(s.send(s.apiKey(owner, `"request:read"`), "POST", templatePreviewPath, template), 403, "forbidden")
	s.fails(s.send(owner, "POST", templatePreviewPath, template, "Origin", "https://example.invalid"), 403, "csrf_rejected")
	s.fails(s.send(readOnly, "POST", notificationTargetsPath, create), 403, "forbidden")

	var rendered gen.NotificationTemplatePreview
	decode(s.send(readOnly, "POST", templatePreviewPath, template), 200, &rendered)
	if rendered.EventType != contract.RequestFulfilmentFailed || rendered.Subject != "Request 5 blocked" ||
		rendered.Text != "tv-hd: monitoring_conflict" || rendered.Html == nil || *rendered.Html != "<b>monitoring_conflict</b>" {
		t.Fatalf("preview = %+v", rendered)
	}
	if s.count("SELECT COUNT(*) FROM notification_targets") != 0 || s.count("SELECT COUNT(*) FROM notification_deliveries") != 0 {
		t.Fatal("preview saved a target or queued a delivery")
	}
	invalid := `{"eventType":"` + contract.RequestFulfilmentFailed + `","subject":"{{#data.state}}","text":"{{data.rootId}}","html":"{{>partial}}"}`
	checkInvalid(s.send(owner, "POST", templatePreviewPath, invalid),
		fieldError{"/subject", "syntax"}, fieldError{"/text", "unknown_variable"}, fieldError{"/html", "partial_not_allowed"})
	checkInvalid(s.send(owner, "POST", notificationTargetsPath, strings.Replace(create, template, invalid+","+template, 1)),
		fieldError{"/templates/0/subject", "syntax"}, fieldError{"/templates/0/text", "unknown_variable"},
		fieldError{"/templates/0/html", "partial_not_allowed"}, fieldError{"/templates/1/eventType", "duplicate_event_type"})

	const key = "staged-email"
	res := s.send(owner, "POST", notificationTargetsPath, create, "Idempotency-Key", key)
	tag := res.Header.Get("ETag")
	id := s.created(res)
	path := notificationTargetsPath + "/" + id
	replay := s.send(owner, "POST", notificationTargetsPath, create, "Idempotency-Key", key)
	if s.created(replay) != id || replay.Header.Get("Idempotent-Replayed") != "true" {
		t.Fatalf("staged create replay = %d %s", replay.StatusCode, replay.body)
	}
	s.fails(sendPatch(readOnly, path, patch(template), tag), 403, "forbidden")
	checkInvalid(sendPatch(owner, path, patch(invalid), tag),
		fieldError{"/templates/0/subject", "syntax"}, fieldError{"/templates/0/text", "unknown_variable"}, fieldError{"/templates/0/html", "partial_not_allowed"})

	next := strings.Replace(template, "Request {{data.requestId}}", "Updated {{subject.id}}", 1)
	var target gen.NotificationTarget
	res = sendPatch(owner, path, patch(next), tag)
	decode(res, 200, &target)
	tag = res.Header.Get("ETag")
	decode(s.send(owner, "GET", path, ""), 200, &target)
	if target.Templates == nil || len(*target.Templates) != 1 || (*target.Templates)[0].Subject != "Updated {{subject.id}}\r\n{{data.state}}" {
		t.Fatalf("stored override = %+v", target.Templates)
	}

	shipped, err := httpapi.New(s.core, s.http.URL)
	s.must(err)
	shippedCall := func(method, path, body, key string) reply {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Origin", s.http.URL)
		if method == "PATCH" {
			r.Header.Set("Content-Type", "application/merge-patch+json")
			r.Header.Set("If-Match", tag)
		} else if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		r.Header.Set("Idempotency-Key", key)
		r.AddCookie(&http.Cookie{Name: "__Host-br_session", Value: owner.cookie})
		w := httptest.NewRecorder()
		shipped.ServeHTTP(w, r)
		return reply{w.Result(), w.Body.Bytes()}
	}
	checkInvalid(shippedCall("POST", templatePreviewPath, template, "preview"), fieldError{"/eventType", "unknown_event_type"})
	for _, k := range []string{"shipped-email", key} {
		checkInvalid(shippedCall("POST", notificationTargetsPath, create, k), fieldError{"/templates/0/eventType", "unknown_event_type"})
	}
	checkInvalid(shippedCall("PATCH", path, patch(next), "shipped-patch"), fieldError{"/templates/0/eventType", "unknown_event_type"})
	for _, p := range []string{path, notificationTargetsPath} {
		res := shippedCall("GET", p, "", "")
		if res.StatusCode != 200 || strings.Contains(string(res.body), contract.RequestFulfilmentFailed) {
			t.Fatalf("shipped %s: %d %s", p, res.StatusCode, res.body)
		}
	}

	// An editor on the shipped API can replace its visible overrides while preserving the staged one.
	res = shippedCall("PATCH", path, `{"name":"Renamed","templates":[]}`, "shipped-edit")
	decode(res, 200, &target)
	if s.count("SELECT COUNT(*) FROM notification_targets") != 1 || target.Name != "Renamed" || target.Templates == nil || len(*target.Templates) != 0 {
		t.Fatalf("shipped edit = %s", res.body)
	}
	tag = res.Header.Get("ETag")
	decode(s.send(owner, "GET", path, ""), 200, &target)
	if target.Templates == nil || len(*target.Templates) != 1 || (*target.Templates)[0].EventType != contract.RequestFulfilmentFailed {
		t.Fatalf("shipped edit removed the staged override: %s", res.body)
	}
	res = sendPatch(owner, path, `{"templates":[]}`, tag)
	decode(res, 200, &target)
	if target.Templates == nil || len(*target.Templates) != 0 {
		t.Fatalf("staged clear = %s", res.body)
	}

	s.fails(s.send(owner, "POST", notificationTargetsPath, fmt.Sprintf(`{"driver":"webhook","name":"Hook","urls":["http://127.0.0.1:1"],"templates":[%s]}`, template)),
		422, "validation_failed")
}
