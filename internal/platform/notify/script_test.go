package notify

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
)

func TestNotificationScriptReceivesEnvelopeAndRestrictedEnvironment(t *testing.T) {
	t.Setenv("BONNYREAD_SCRIPT_TEST_PRIVATE", "synthetic-unrelated-secret")
	dir := t.TempDir()
	path := filepath.Join(dir, "synthetic-hook")
	program := `#!/bin/sh
set -eu
test -z "${BONNYREAD_SCRIPT_TEST_PRIVATE+x}"
test "$BONNYREAD_EVENT_TYPE" = "file.imported"
test "$1" = '$literal_arg'
input=$(cat)
test "$input" = "$(cat "$BONNYREAD_EVENT_FILE")"
printf '%s' "$input"
printf ':' >&2
head -c 70000 /dev/zero | tr '\000' 'x'
`
	requireOK(t, os.WriteFile(path, []byte(program), 0700))
	db, service, _ := openNotificationStore(t, filepath.Join(dir, "state"), Options{AllowScripts: true})
	ctx := t.Context()
	err := db.Catalog.NotificationTarget.Create().SetID("script").SetName("Local script").
		SetImpl(notificationtarget.ImplScript).SetUrls([]string{}).SetScriptArgs([]string{"$literal_arg"}).
		SetScriptPath(path).Exec(ctx)
	requireOK(t, err)
	row, err := db.Catalog.NotificationTarget.Get(ctx, "script")
	requireOK(t, err)
	now := time.Now().UTC()
	event := contract.NewEnvelope(contract.FileImported, contract.Instance{}, movieSource(), now)
	result, err := service.send(ctx, row, "fixture", event, false)
	requireOK(t, err)
	body, err := json.Marshal(event)
	requireOK(t, err)
	if result.status != notificationdelivery.StatusSent || len(result.output) != outputLimit || !strings.HasPrefix(result.output, string(body)+":") {
		t.Fatalf("script status=%s output length=%d", result.status, len(result.output))
	}
	service.AllowScripts = false
	result, err = service.send(ctx, row, "fixture", event, false)
	requireOK(t, err)
	if result.attempted || result.status != notificationdelivery.StatusSkipped || result.failure != "scripts_disabled" {
		t.Fatalf("disabled script ran: %+v", result)
	}
	issues, err := (ScriptCheck{Service: service}).Run(ctx)
	requireOK(t, err)
	if len(issues) != 1 || issues[0].Code != "platform.notification_scripts_disabled" {
		t.Fatalf("unexpected script health issues: %+v", issues)
	}
	// PLT-094 names the absent or non-executable script platform.script_missing.
	service.AllowScripts = true
	requireOK(t, os.Chmod(path, 0o600))
	issues, err = (ScriptCheck{Service: service}).Run(ctx)
	requireOK(t, err)
	if len(issues) != 1 || issues[0].Code != "platform.script_missing" || issues[0].Subject != "script" {
		t.Fatalf("non-executable script issues: %+v", issues)
	}
	requireOK(t, os.Remove(path))
	issues, err = (ScriptCheck{Service: service}).Run(ctx)
	requireOK(t, err)
	if len(issues) != 1 || issues[0].Code != "platform.script_missing" {
		t.Fatalf("absent script issues: %+v", issues)
	}
}
