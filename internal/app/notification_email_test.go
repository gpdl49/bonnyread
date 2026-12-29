package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestNotificationEmailTargetsAndTemplates(t *testing.T) {
	const (
		username = "synthetic-smtp-login"
		password = "synthetic-smtp-secret-value"
	)
	h := openIdentityApp(t, func(config *Config) {
		config.Database = notificationTestDatabase(t)
	})
	owner := cookieCredential(h.login())
	secretFree := func(w *httptest.ResponseRecorder) {
		t.Helper()
		if strings.Contains(w.Body.String(), password) || strings.Contains(w.Body.String(), username) {
			t.Fatalf("response echoes SMTP credentials: %s", w.Body)
		}
	}

	catalog := h.send("GET", "/api/v1/notification-templates", "", owner)
	h.expect(catalog, 200, "")
	templates := decode[gen.NotificationTemplateCatalog](t, catalog)
	if len(templates.Items) != len(contract.Types)+1 {
		t.Fatalf("template catalog has %d items", len(templates.Items))
	}
	for _, item := range templates.Items {
		if item.Template.Subject == "" || item.Template.Text == "" || item.Template.Html == nil || len(item.Variables) == 0 {
			t.Fatalf("incomplete default template: %+v", item)
		}
	}

	preview := h.send("POST", "/api/v1/notification-templates/preview",
		`{"eventType":"download.grabbed","subject":"Got {{data.releaseTitle}}","text":"{{#data.targets}}{{slot}}{{/data.targets}}","html":"<b>{{instance.name}}</b>"}`, owner)
	h.expect(preview, 200, "")
	rendered := decode[gen.NotificationTemplatePreview](t, preview)
	if rendered.Subject != "Got Synthetic.Movie.2024.1080p.WEB-DL-GROUP" || rendered.Text != "1080p" || rendered.Html == nil || *rendered.Html != "<b>Bonnyread</b>" {
		t.Fatalf("preview = %+v", rendered)
	}
	invalid := h.send("POST", "/api/v1/notification-templates/preview",
		`{"eventType":"download.failed","subject":"{{#data.targets}}","text":"{{data.reason}}"}`, owner)
	h.expect(invalid, 422, "template_invalid")
	var problem struct {
		Errors []struct{ Pointer, Code string } `json:"errors"`
	}
	if err := json.Unmarshal(invalid.Body.Bytes(), &problem); err != nil || len(problem.Errors) != 2 ||
		problem.Errors[0].Pointer != "/subject" || problem.Errors[0].Code != "syntax" ||
		problem.Errors[1].Pointer != "/text" || problem.Errors[1].Code != "unknown_variable" {
		t.Fatalf("template problem = %s", invalid.Body)
	}

	const collection = "/api/v1/notification-targets"
	email := `{"host":"smtp.example.invalid","security":"starttls","username":"` + username + `","password":"` + password +
		`","from":"Bonnyread <bonnyread@example.invalid>","to":["ops@example.invalid"]}`
	plaintext := h.send("POST", collection, `{"driver":"email","name":"Mail","email":{"host":"smtp.example.invalid","security":"none","from":"a@example.invalid","to":["b@example.invalid"]}}`, owner)
	h.expect(plaintext, 422, "validation_failed")
	if !strings.Contains(plaintext.Body.String(), "Plaintext SMTP is allowed only to localhost") {
		t.Fatalf("plaintext problem = %s", plaintext.Body)
	}
	badTemplate := h.send("POST", collection, `{"driver":"email","name":"Mail","email":`+email+
		`,"templates":[{"eventType":"file.imported","subject":"ok","text":"{{data.secret}}"},{"eventType":"file.imported","subject":"x","text":"x"}]}`, owner)
	h.expect(badTemplate, 422, "template_invalid")
	secretFree(badTemplate)
	if !strings.Contains(badTemplate.Body.String(), `"pointer":"/templates/0/text"`) || !strings.Contains(badTemplate.Body.String(), `"code":"duplicate_event_type"`) {
		t.Fatalf("template problem = %s", badTemplate.Body)
	}
	webhookTemplates := h.send("POST", collection, `{"driver":"webhook","name":"Hook","urls":["http://127.0.0.1:1/x"],"templates":[]}`, owner)
	h.expect(webhookTemplates, 422, "validation_failed")

	created := h.send("POST", collection, `{"driver":"email","name":"Mail","email":`+email+
		`,"templates":[{"eventType":"file.imported","subject":"Imported {{data.file.path}}","text":"{{data.releaseTitle}}"}],`+
		`"subscriptions":[{"eventPattern":"file.imported"}]}`, owner)
	h.expect(created, 201, "")
	secretFree(created)
	target := decode[gen.NotificationTarget](t, created)
	if target.Driver != gen.NotificationDriver("email") || target.Email == nil || !target.Email.UsernameSet || !target.Email.PasswordSet ||
		target.Email.Port != 587 || target.Email.Security != "starttls" || target.Templates == nil || len(*target.Templates) != 1 {
		t.Fatalf("created = %s", created.Body)
	}
	path := collection + "/" + target.Id.String()
	read := h.send("GET", path, "", owner)
	h.expect(read, 200, "")
	secretFree(read)
	list := h.send("GET", collection, "", owner)
	h.expect(list, 200, "")
	secretFree(list)

	patch := func(body, tag string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("PATCH", path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:50000"
		r.Header.Set("Origin", identityOrigin)
		r.Header.Set("Content-Type", "application/merge-patch+json")
		r.Header.Set("If-Match", tag)
		r.AddCookie(owner.cookie)
		w := httptest.NewRecorder()
		h.handler.ServeHTTP(w, r)
		return w
	}
	renamed := patch(`{"name":"Renamed mail"}`, created.Header().Get("ETag"))
	h.expect(renamed, 200, "")
	row, err := h.core.store.Catalog.NotificationTarget.Get(t.Context(), target.Id.String())
	if err != nil || row.SMTPUsername != username || row.SMTPPassword != password {
		t.Fatalf("rename changed stored credentials: %v", err)
	}
	cleared := patch(`{"email":{"host":"smtp.example.invalid","port":2525,"security":"implicit_tls","password":null,"from":"bonnyread@example.invalid","to":["ops@example.invalid"]},"templates":[]}`,
		renamed.Header().Get("ETag"))
	h.expect(cleared, 200, "")
	updated := decode[gen.NotificationTarget](t, cleared)
	if updated.Email == nil || !updated.Email.UsernameSet || updated.Email.PasswordSet || updated.Email.Port != 2525 ||
		updated.Templates == nil || len(*updated.Templates) != 0 {
		t.Fatalf("updated = %s", cleared.Body)
	}

	audits, err := h.core.store.Catalog.AuditEvent.Query().All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, audit := range audits {
		encoded, _ := json.Marshal(audit.Diff)
		if strings.Contains(string(encoded), password) {
			t.Fatalf("audit %s records the SMTP password", audit.Action)
		}
	}
	if w := h.send("DELETE", path, "", owner); w.Code != http.StatusPreconditionRequired {
		t.Fatalf("delete without If-Match = %d", w.Code)
	}
}

// notificationTestDatabase lets the existing CI lanes exercise the same API
// fixtures on SQLite and on an isolated PostgreSQL schema.
func notificationTestDatabase(t *testing.T) store.DatabaseConfig {
	t.Helper()
	if os.Getenv("BONNYREAD_TEST_POSTGRES_DSN") == "" {
		return store.DatabaseConfig{}
	}
	return store.PostgreSQL(storetest.PostgresDSN(t))
}
