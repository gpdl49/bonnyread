package notify

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
	"github.com/riverqueue/river"
)

// Synthetic credentials. Pushover keys are 30 alphanumeric characters.
const (
	fixtureBotToken     = "123456:synthetic-telegram-bot-token"
	fixturePushoverApp  = "azGDORePK8gMaC0QOYAMyEEuzJnyUi"
	fixturePushoverUser = "uQiRzpo4DXghDmr9QzzfQu27cmVRsG"
)

type capturedRequest struct {
	method, path, query string
	header              http.Header
	body                map[string]any
}

// fixtureServer records each request and answers with the next status in
// statuses (200 when they run out) and, for Kavita authentication, a token.
func fixtureServer(t *testing.T, statuses ...int) (*httptest.Server, func() []capturedRequest) {
	t.Helper()
	var mu sync.Mutex
	var seen []capturedRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		request := capturedRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone()}
		if len(raw) != 0 {
			if err := json.Unmarshal(raw, &request.body); err != nil {
				t.Errorf("request body is not JSON: %q", raw)
			}
		}
		mu.Lock()
		seen = append(seen, request)
		status := http.StatusOK
		if len(statuses) > 0 {
			status, statuses = statuses[0], statuses[1:]
		}
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/api/Plugin/authenticate") && status == http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"username":"fixture","token":"synthetic-kavita-session","preferences":{"theme":"dark"}}`)
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"echo":"`+fixtureBotToken+`"}`) // Responses must never be stored.
	}))
	t.Cleanup(server.Close)
	return server, func() []capturedRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]capturedRequest(nil), seen...)
	}
}

func messageEvent() contract.Envelope {
	source := movieSource()
	source.Data = json.RawMessage(`{"downloadId":"fixture","releaseTitle":"Fixture.Movie.2026.1080p <@everyone> & co","targets":[{"itemId":"42","slot":"1080p"}]}`)
	return contract.NewEnvelope(contract.Grabbed, contract.Instance{Name: "home", URL: "http://localhost"}, source, time.Now().UTC())
}

func priority(value int) *int { return &value }

func TestMessageDrivers(t *testing.T) {
	cases := []struct {
		impl      notificationtarget.Impl
		path      string // fixture URL suffix stored as the target URL
		token     string
		recipient string
		message   contract.Message
		check     func(*testing.T, []capturedRequest)
	}{
		{impl: notificationtarget.ImplDiscord, path: "/api/webhooks/1/synthetic", check: func(t *testing.T, seen []capturedRequest) {
			request := only(t, seen, "/api/webhooks/1/synthetic")
			embeds := request.body["embeds"].([]any)
			embed := embeds[0].(map[string]any)
			if !strings.Contains(embed["title"].(string), "Fixture.Movie") || embed["description"] == "" {
				t.Fatalf("discord embed = %v", embed)
			}
			if mentions := request.body["allowed_mentions"].(map[string]any)["parse"].([]any); len(mentions) != 0 {
				t.Fatalf("discord allowed_mentions = %v", mentions)
			}
		}},
		{impl: notificationtarget.ImplSlack, path: "/services/T0/B0/synthetic", check: func(t *testing.T, seen []capturedRequest) {
			text := only(t, seen, "/services/T0/B0/synthetic").body["text"].(string)
			if !strings.Contains(text, "&lt;@everyone&gt; &amp; co") || strings.Contains(text, "<@everyone>") {
				t.Fatalf("slack text is not escaped: %q", text)
			}
		}},
		{impl: notificationtarget.ImplTelegram, path: "/tg", token: fixtureBotToken, recipient: "-1001234567890", check: func(t *testing.T, seen []capturedRequest) {
			request := only(t, seen, "/tg/bot"+fixtureBotToken+"/sendMessage")
			if request.body["chat_id"] != "-1001234567890" || !strings.Contains(request.body["text"].(string), "Fixture.Movie") ||
				request.body["parse_mode"] != nil {
				t.Fatalf("telegram body = %v", request.body)
			}
		}},
		{impl: notificationtarget.ImplNtfy, path: "/ntfy", token: "tk_synthetic", recipient: "bonnyread-alerts",
			message: contract.Message{Priority: priority(4), Tags: []string{"movie_camera"}}, check: func(t *testing.T, seen []capturedRequest) {
				request := only(t, seen, "/ntfy")
				if request.header.Get("Authorization") != "Bearer tk_synthetic" || request.body["topic"] != "bonnyread-alerts" ||
					request.body["priority"] != float64(4) || request.body["tags"].([]any)[0] != "movie_camera" || request.body["title"] == "" {
					t.Fatalf("ntfy request = %v %v", request.header, request.body)
				}
			}},
		{impl: notificationtarget.ImplGotify, path: "/gotify", token: "Asynthetic.gotify", message: contract.Message{Priority: priority(8)},
			check: func(t *testing.T, seen []capturedRequest) {
				request := only(t, seen, "/gotify/message")
				if request.header.Get("X-Gotify-Key") != "Asynthetic.gotify" || request.body["priority"] != float64(8) || request.body["message"] == "" {
					t.Fatalf("gotify request = %v %v", request.header, request.body)
				}
			}},
		{impl: notificationtarget.ImplPushover, path: "", token: fixturePushoverApp, recipient: fixturePushoverUser, message: contract.Message{Priority: priority(-1)},
			check: func(t *testing.T, seen []capturedRequest) {
				request := only(t, seen, "/1/messages.json")
				if request.body["token"] != fixturePushoverApp || request.body["user"] != fixturePushoverUser || request.body["priority"] != float64(-1) {
					t.Fatalf("pushover body = %v", request.body)
				}
			}},
		{impl: notificationtarget.ImplApprise, path: "/notify/apprise", message: contract.Message{Tags: []string{"admins", "family"}},
			check: func(t *testing.T, seen []capturedRequest) {
				request := only(t, seen, "/notify/apprise")
				if request.body["type"] != "info" || request.body["tag"] != "admins,family" || request.body["body"] == "" {
					t.Fatalf("apprise body = %v", request.body)
				}
			}},
		{impl: notificationtarget.ImplKavita, path: "/kavita", token: "synthetic-kavita-key", check: func(t *testing.T, seen []capturedRequest) {
			if len(seen) != 2 {
				t.Fatalf("kavita requests = %d, want authenticate and scan", len(seen))
			}
			auth, scan := seen[0], seen[1]
			if auth.path != "/kavita/api/Plugin/authenticate" || auth.method != http.MethodPost ||
				!strings.Contains(auth.query, "apiKey=synthetic-kavita-key") || !strings.Contains(auth.query, "pluginName=Bonnyread") {
				t.Fatalf("kavita authenticate = %+v", auth)
			}
			if scan.path != "/kavita/api/Library/scan-all" || scan.header.Get("Authorization") != "Bearer synthetic-kavita-session" {
				t.Fatalf("kavita scan = %+v", scan)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(string(tc.impl), func(t *testing.T) {
			server, seen := fixtureServer(t)
			_, service, _ := openNotificationStore(t, t.TempDir(), Options{})
			target := &ent.NotificationTarget{ID: "fixture", Impl: tc.impl, Enabled: true,
				Urls: []string{server.URL + tc.path}, AccessToken: tc.token, Recipient: tc.recipient, Message: tc.message}
			if err := ValidateMessage(tc.impl, target.Urls, tc.token, tc.recipient, tc.message); err != nil {
				t.Fatalf("fixture settings rejected: %v", err)
			}
			result, err := service.send(t.Context(), target, "delivery", messageEvent(), false)
			requireOK(t, err)
			if result.status != notificationdelivery.StatusSent || !result.attempted || result.output != "" {
				t.Fatalf("result = %+v", result)
			}
			for _, request := range seen() {
				if request.method != http.MethodPost {
					t.Fatalf("method = %s", request.method)
				}
				if request.body != nil && request.header.Get("Content-Type") != "application/json" {
					t.Fatalf("content type = %q", request.header.Get("Content-Type"))
				}
			}
			tc.check(t, seen())
		})
	}
}

func only(t *testing.T, seen []capturedRequest, path string) capturedRequest {
	t.Helper()
	if len(seen) != 1 || seen[0].path != path {
		t.Fatalf("requests = %+v, want one to %s", seen, path)
	}
	return seen[0]
}

func TestMessageDriverFailures(t *testing.T) {
	_, service, _ := openNotificationStore(t, t.TempDir(), Options{})
	server, _ := fixtureServer(t, http.StatusTooManyRequests, http.StatusUnauthorized)
	target := &ent.NotificationTarget{ID: "fixture", Impl: notificationtarget.ImplTelegram, Enabled: true,
		Urls: []string{server.URL}, AccessToken: fixtureBotToken, Recipient: "@bonnyread_alerts"}
	for range 2 {
		result, err := service.send(t.Context(), target, "delivery", messageEvent(), false)
		requireOK(t, err)
		if result.status != notificationdelivery.StatusRetrying || result.failure != "receiver_rejected" || result.output != "" {
			t.Fatalf("rejected result = %+v", result)
		}
	}
	// Kavita: a rejected API key stops before the scan.
	kavita, seen := fixtureServer(t, http.StatusUnauthorized)
	target = &ent.NotificationTarget{ID: "kavita", Impl: notificationtarget.ImplKavita, Enabled: true,
		Urls: []string{kavita.URL}, AccessToken: "wrong"}
	result, err := service.send(t.Context(), target, "delivery", messageEvent(), false)
	requireOK(t, err)
	if result.status != notificationdelivery.StatusRetrying || result.httpStatus != http.StatusUnauthorized || len(seen()) != 1 {
		t.Fatalf("kavita rejected = %+v after %d requests", result, len(seen()))
	}
	// Unreachable receivers retry; stored settings that no longer validate fail.
	server.Close()
	result, err = service.send(t.Context(), &ent.NotificationTarget{ID: "gone", Impl: notificationtarget.ImplDiscord,
		Urls: []string{server.URL}}, "delivery", messageEvent(), false)
	requireOK(t, err)
	if result.status != notificationdelivery.StatusRetrying || result.failure != "receiver_unreachable" {
		t.Fatalf("unreachable = %+v", result)
	}
	result, err = service.send(t.Context(), &ent.NotificationTarget{ID: "bad", Impl: notificationtarget.ImplNtfy,
		Urls: []string{server.URL}}, "delivery", messageEvent(), false)
	requireOK(t, err)
	if result.status != notificationdelivery.StatusFailed || result.failure != "message_settings_invalid" {
		t.Fatalf("invalid settings = %+v", result)
	}
}

func TestMessageTemplateOverride(t *testing.T) {
	server, seen := fixtureServer(t)
	_, service, _ := openNotificationStore(t, t.TempDir(), Options{})
	target := &ent.NotificationTarget{ID: "fixture", Impl: notificationtarget.ImplGotify, Enabled: true,
		Urls: []string{server.URL}, AccessToken: "token", Templates: []contract.Template{{
			EventType: contract.Grabbed, Subject: "Grabbed {{data.releaseTitle}}", Text: "for {{instance.name}}",
		}}}
	_, err := service.send(t.Context(), target, "delivery", messageEvent(), false)
	requireOK(t, err)
	body := only(t, seen(), "/message").body
	if body["title"] != "Grabbed Fixture.Movie.2026.1080p <@everyone> & co" || body["message"] != "for home" {
		t.Fatalf("templated body = %v", body)
	}
}

func TestMessageDeliveredThroughRoute(t *testing.T) {
	server, seen := fixtureServer(t)
	ctx := t.Context()
	db, _, _ := openNotificationStore(t, t.TempDir(), Options{Instance: contract.Instance{Name: "local", URL: "http://localhost"}})
	requireOK(t, db.Catalog.NotificationTarget.Create().SetID("ntfy").SetName("ntfy").SetImpl(notificationtarget.ImplNtfy).
		SetUrls([]string{server.URL}).SetScriptArgs([]string{}).SetRecipient("bonnyread").Exec(ctx))
	requireOK(t, db.Catalog.NotificationSubscription.Create().SetTargetID("ntfy").SetEventPattern("file.*").SetFilter(contract.Filter{}).Exec(ctx))
	requireOK(t, db.Queue.Start(ctx))
	requireOK(t, db.Transact(ctx, func(tx *store.Tx) error {
		return tx.Publish(ctx, "notifications", contract.FileImported, movieSource())
	}))
	await(t, func() bool {
		row, err := db.Catalog.NotificationDelivery.Query().Only(ctx)
		return err == nil && row.Status == notificationdelivery.StatusSent
	})
	request := only(t, seen(), "/")
	if request.body["topic"] != "bonnyread" || request.header.Get("Authorization") != "" {
		t.Fatalf("routed ntfy request = %+v", request)
	}
	jobs, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds((deliverArgs{}).Kind()))
	requireOK(t, err)
	if len(jobs.Jobs) != 1 || jobs.Jobs[0].Queue != Queue {
		t.Fatalf("deliver jobs = %+v", jobs.Jobs)
	}
}

func TestValidateMessage(t *testing.T) {
	url := []string{"https://example.test"}
	cases := []struct {
		name      string
		impl      notificationtarget.Impl
		urls      []string
		token     string
		recipient string
		message   contract.Message
		ok        bool
	}{
		{"discord", notificationtarget.ImplDiscord, url, "", "", contract.Message{}, true},
		{"discord without URL", notificationtarget.ImplDiscord, nil, "", "", contract.Message{}, false},
		{"discord token", notificationtarget.ImplDiscord, url, "x", "", contract.Message{}, false},
		{"slack priority", notificationtarget.ImplSlack, url, "", "", contract.Message{Priority: priority(1)}, false},
		{"telegram default API", notificationtarget.ImplTelegram, nil, fixtureBotToken, "@bonnyread_alerts", contract.Message{}, true},
		{"telegram bad chat", notificationtarget.ImplTelegram, nil, fixtureBotToken, "chat id", contract.Message{}, false},
		{"telegram token with path", notificationtarget.ImplTelegram, nil, "1/../x", "42", contract.Message{}, false},
		{"telegram two URLs", notificationtarget.ImplTelegram, []string{"https://a.test", "https://b.test"}, fixtureBotToken, "42", contract.Message{}, false},
		{"ntfy anonymous", notificationtarget.ImplNtfy, url, "", "alerts", contract.Message{Priority: priority(5)}, true},
		{"ntfy priority", notificationtarget.ImplNtfy, url, "", "alerts", contract.Message{Priority: priority(6)}, false},
		{"ntfy topic", notificationtarget.ImplNtfy, url, "", "a/b", contract.Message{}, false},
		{"ntfy tag", notificationtarget.ImplNtfy, url, "", "alerts", contract.Message{Tags: []string{"bad tag"}}, false},
		{"gotify without token", notificationtarget.ImplGotify, url, "", "", contract.Message{}, false},
		{"gotify recipient", notificationtarget.ImplGotify, url, "synthetic-gotify", "x", contract.Message{}, false},
		{"gotify tags", notificationtarget.ImplGotify, url, "synthetic-gotify", "", contract.Message{Tags: []string{"a"}}, false},
		{"pushover", notificationtarget.ImplPushover, nil, fixturePushoverApp, fixturePushoverUser, contract.Message{Priority: priority(1)}, true},
		{"pushover emergency", notificationtarget.ImplPushover, nil, fixturePushoverApp, fixturePushoverUser, contract.Message{Priority: priority(2)}, false},
		{"pushover short key", notificationtarget.ImplPushover, nil, fixturePushoverApp, "short", contract.Message{}, false},
		{"apprise tags", notificationtarget.ImplApprise, url, "", "", contract.Message{Tags: []string{"a", "b"}}, true},
		{"kavita", notificationtarget.ImplKavita, url, "key", "", contract.Message{}, true},
		{"kavita without key", notificationtarget.ImplKavita, url, "", "", contract.Message{}, false},
		{"token with newline", notificationtarget.ImplGotify, url, "a\nb", "", contract.Message{}, false},
		{"webhook", notificationtarget.ImplWebhook, url, "", "", contract.Message{}, false},
	}
	for _, tc := range cases {
		err := ValidateMessage(tc.impl, tc.urls, tc.token, tc.recipient, tc.message)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok %v", tc.name, err, tc.ok)
		}
		if err != nil && (strings.Contains(err.Error(), tc.token) && tc.token != "" || strings.Contains(err.Error(), fixturePushoverUser)) {
			t.Errorf("%s: error leaks settings: %v", tc.name, err)
		}
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("héllo wörld", 6); got != "héllo…" {
		t.Fatalf("truncate = %q", got)
	}
	if got := truncate("short", 6); got != "short" {
		t.Fatalf("truncate = %q", got)
	}
}
