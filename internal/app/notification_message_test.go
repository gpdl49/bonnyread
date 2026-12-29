package app

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// Chat, push and Kavita drivers (PLT-079) keep tokens and recipients
// write-only, validate per driver and accept template overrides.
func TestNotificationMessageTargets(t *testing.T) {
	const (
		token     = "123456:synthetic-telegram-bot-token"
		recipient = "-1009876543210"
	)
	h := openIdentityApp(t, func(config *Config) {
		config.Database = notificationTestDatabase(t)
	})
	owner := cookieCredential(h.login())
	secretFree := func(w *httptest.ResponseRecorder) {
		t.Helper()
		if strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), recipient) {
			t.Fatalf("response echoes message credentials: %s", w.Body)
		}
	}
	const collection = "/api/v1/notification-targets"
	for _, body := range []string{
		`{"driver":"telegram","name":"TG","message":{"accessToken":"` + token + `"}}`,                          // recipient missing
		`{"driver":"telegram","name":"TG","message":{"accessToken":"` + token + `","recipient":"not a chat"}}`, // bad chat
		`{"driver":"discord","name":"D"}`, // URL missing
		`{"driver":"discord","name":"D","urls":["https://discord.invalid/api/webhooks/1/x"],"message":{"priority":1}}`, // no priority
		`{"driver":"ntfy","name":"N","urls":["https://ntfy.invalid"],"message":{"recipient":"alerts","priority":9}}`,   // range
		`{"driver":"kavita","name":"K","urls":["https://kavita.invalid"],"message":{"accessToken":"k"},"templates":[]}`,
		`{"driver":"webhook","name":"W","urls":["https://hook.invalid"],"message":{"tags":["a"]}}`,
		`{"driver":"gotify","name":"G","urls":["https://gotify.invalid"],"message":{"accessToken":"g"},"minimumSeverity":"error"}`,
	} {
		w := h.send("POST", collection, body, owner)
		h.expect(w, 422, "validation_failed")
		secretFree(w)
	}

	created := h.send("POST", collection, `{"driver":"telegram","name":"Telegram","message":{"accessToken":"`+token+
		`","recipient":"`+recipient+`"},"templates":[{"eventType":"file.imported","subject":"Imported","text":"{{data.releaseTitle}}"}],`+
		`"subscriptions":[{"eventPattern":"file.*"}]}`, owner)
	h.expect(created, 201, "")
	secretFree(created)
	target := decode[gen.NotificationTarget](t, created)
	if target.Driver != gen.Telegram || target.Message == nil || !target.Message.AccessTokenSet || !target.Message.RecipientSet ||
		target.Message.Priority != nil || target.Templates == nil || len(*target.Templates) != 1 || target.UrlsSet || target.Email != nil {
		t.Fatalf("created = %s", created.Body)
	}
	path := collection + "/" + target.Id.String()
	read := h.send("GET", path, "", owner)
	h.expect(read, 200, "")
	secretFree(read)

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
	renamed := patch(`{"name":"Renamed","message":{}}`, created.Header().Get("ETag"))
	h.expect(renamed, 200, "")
	row, err := h.core.store.Catalog.NotificationTarget.Get(t.Context(), target.Id.String())
	if err != nil || row.AccessToken != token || row.Recipient != recipient {
		t.Fatalf("rename changed stored credentials: %v", err)
	}
	// Clearing the recipient of a Telegram target fails validation.
	cleared := patch(`{"message":{"recipient":null}}`, renamed.Header().Get("ETag"))
	h.expect(cleared, 422, "validation_failed")

	ntfy := h.send("POST", collection, `{"driver":"ntfy","name":"ntfy","urls":["https://ntfy.invalid"],`+
		`"message":{"recipient":"synthetic-ntfy-topic","priority":4,"tags":["tv","warning"]}}`, owner)
	h.expect(ntfy, 201, "")
	created = ntfy
	target = decode[gen.NotificationTarget](t, ntfy)
	if target.Message == nil || target.Message.AccessTokenSet || target.Message.Priority == nil || *target.Message.Priority != 4 ||
		strings.Join(target.Message.Tags, ",") != "tv,warning" || !target.UrlsSet {
		t.Fatalf("ntfy = %s", ntfy.Body)
	}
	path = collection + "/" + target.Id.String()
	reset := patch(`{"message":{"priority":null,"tags":[]}}`, created.Header().Get("ETag"))
	h.expect(reset, 200, "")
	target = decode[gen.NotificationTarget](t, reset)
	if target.Message.Priority != nil || len(target.Message.Tags) != 0 || !target.Message.RecipientSet {
		t.Fatalf("reset = %s", reset.Body)
	}

	kavita := h.send("POST", collection, `{"driver":"kavita","name":"Kavita","urls":["https://kavita.invalid"],"message":{"accessToken":"synthetic-kavita-key"}}`, owner)
	h.expect(kavita, 201, "")
	if target := decode[gen.NotificationTarget](t, kavita); target.Templates != nil || target.Message == nil || !target.Message.AccessTokenSet {
		t.Fatalf("kavita = %s", kavita.Body)
	}
	if strings.Contains(kavita.Body.String(), "synthetic-kavita-key") {
		t.Fatalf("kavita response echoes the API key: %s", kavita.Body)
	}
}
