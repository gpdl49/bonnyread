package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
)

func TestNotificationScriptRequiresUnscopedOwner(t *testing.T) {
	f := openScopeFixture(t)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(receiver.Close)

	script := filepath.Join(t.TempDir(), "fixture-script")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s' \"$0\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	const collection = "/api/v1/notification-targets"
	const arg = "synthetic-script-argument"
	create := fmt.Sprintf(`{"driver":"script","name":"Synthetic script","scriptPath":%q,"scriptArguments":[%q]}`, script, arg)
	update := fmt.Sprintf(`{"name":"Edited script","enabled":false,"scriptPath":%q,"scriptArguments":[]}`, script)

	ownerCreated := f.call("POST", collection, create, f.owner)
	f.expect(ownerCreated, 201, "")
	target := decode[gen.NotificationTarget](t, ownerCreated)
	if target.ScriptPath == nil || *target.ScriptPath != script || !target.ScriptArgumentsSet || strings.Contains(ownerCreated.Body.String(), arg) {
		t.Fatalf("Owner script settings had incorrect visibility: %s", ownerCreated.Body)
	}
	path := collection + "/" + target.Id.String()
	tag := ownerCreated.Header().Get("ETag")
	ownerTest := f.call("POST", path+"/test", "", f.owner)
	f.expect(ownerTest, 200, "")
	if delivery := decode[gen.NotificationDelivery](t, ownerTest); delivery.Status != "sent" || delivery.Output == nil || *delivery.Output != script {
		t.Fatalf("Owner could not run the script: %s", ownerTest.Body)
	}

	adminID, _ := f.newUser("notification-admin", "admin")
	admin := f.loginAs("notification-admin")
	scopedID, scoped := f.scopedUser("notification-scoped-admin",
		fmt.Sprintf(`{"role":"admin","libraryGroupIds":[%q]}`, f.groups["A"]))
	for _, actor := range []struct {
		name, id string
		cookie   *http.Cookie
	}{{"admin", adminID, admin}, {"scoped admin", scopedID, scoped}} {
		t.Log(actor.name)
		for _, call := range []struct {
			method, route, body string
		}{{"POST", collection, create}, {"PATCH", path, update}, {"DELETE", path, ""}, {"POST", path + "/test", ""}} {
			headers := []string{"If-Match", tag}
			if call.method == "PATCH" {
				headers = append(headers, "Content-Type", "application/merge-patch+json")
			}
			f.expect(f.call(call.method, call.route, call.body, actor.cookie, headers...), 403, "forbidden")
		}
		rows, err := f.core.store.Catalog.AuditEvent.Query().Where(
			auditevent.ActorUserIDEQ(actor.id), auditevent.OutcomeEQ(auditevent.OutcomeDenied),
		).All(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var actions []string
		for _, row := range rows {
			actions = append(actions, row.OperationID+" "+row.Action)
		}
		slices.Sort(actions)
		want := []string{"createNotificationTarget notification:create", "deleteNotificationTarget notification:delete",
			"testNotificationTarget notification:execute", "updateNotificationTarget notification:update"}
		if !slices.Equal(actions, want) {
			t.Fatalf("audit denials = %v, want %v", actions, want)
		}
		for _, route := range []string{path, collection, path + "/deliveries"} {
			read := f.call("GET", route, "", actor.cookie)
			f.expect(read, 200, "")
			if strings.Contains(read.Body.String(), script) || strings.Contains(read.Body.String(), arg) {
				t.Fatal("a script setting was disclosed")
			}
		}
		webhook := f.call("POST", collection, fmt.Sprintf(`{"name":"Synthetic webhook","driver":"webhook","urls":[%q]}`, receiver.URL), actor.cookie)
		f.expect(webhook, 201, "")
		webhookID := decode[gen.NotificationTarget](t, webhook).Id
		webhookPath := collection + "/" + webhookID.String()
		edited := f.call("PATCH", webhookPath, `{"name":"Edited webhook"}`, actor.cookie, "If-Match", webhook.Header().Get("ETag"),
			"Content-Type", "application/merge-patch+json")
		f.expect(edited, 200, "")
		tested := f.call("POST", webhookPath+"/test", "", actor.cookie)
		f.expect(tested, 200, "")
		if delivery := decode[gen.NotificationDelivery](t, tested); delivery.Status != "sent" || delivery.HttpStatus == nil || *delivery.HttpStatus != 204 {
			t.Fatalf("Admin could not test the webhook: %s", tested.Body)
		}
		f.expect(f.call("DELETE", webhookPath, "", actor.cookie, "If-Match", edited.Header().Get("ETag")), 204, "")
	}
	ownerUpdated := f.call("PATCH", path, update, f.owner, "If-Match", tag, "Content-Type", "application/merge-patch+json")
	f.expect(ownerUpdated, 200, "")
	f.core.notifications.AllowScripts = false
	f.expect(f.call("POST", path+"/test", "", f.owner), 422, "validation_failed")
	f.expect(f.call("POST", collection, create, f.owner), 422, "validation_failed")
	f.expect(f.call("DELETE", path, "", f.owner, "If-Match", ownerUpdated.Header().Get("ETag")), 204, "")
}
