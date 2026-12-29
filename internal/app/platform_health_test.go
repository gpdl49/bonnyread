package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestExternalBackupAcknowledgement(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			postgres := engine == "postgres"
			h := openIdentityApp(t, func(config *Config) {
				if postgres {
					config.Database = store.PostgreSQL(storetest.PostgresDSN(t))
				}
			})
			owner := h.login()
			h.createUser(owner, "ada", "admin")
			h.createUser(owner, "nora", "member")
			admin, member := h.loginAs("ada"), h.loginAs("nora")
			checks := h.core.observability.health.CheckIDs()
			for id, want := range map[string]bool{
				"colocation": true, "external_backup": postgres, "clock_skew": postgres, "listener": postgres,
				"backup_failed": !postgres, "sqlite_integrity": !postgres,
			} {
				if slices.Contains(checks, id) != want {
					t.Fatalf("check %s registered = %v, want %v", id, !want, want)
				}
			}
			type settings struct {
				ExternalBackupAcknowledged   bool
				ExternalBackupAcknowledgedAt string
				ExternalBackupRequired       bool
				Version                      int
			}
			get := func() settings {
				w := h.send("GET", "/api/v1/settings/backup", "", cookieCredential(admin))
				h.expect(w, 200, "")
				return decode[settings](t, w)
			}
			if got := get(); got != (settings{ExternalBackupRequired: postgres, Version: 1}) {
				t.Fatalf("default settings = %+v", got)
			}
			// raised runs the registered check and reports whether its issue is active.
			raised := func() bool {
				if !postgres {
					return false
				}
				if err := h.core.observability.health.RunCheck(t.Context(), "external_backup"); err != nil {
					t.Fatal(err)
				}
				list, err := h.core.ListHealthIssues(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				for _, issue := range list.Issues {
					if issue.Code == health.CodeNoExternalBackup {
						return true
					}
				}
				return false
			}
			if raised() != postgres {
				t.Fatal("unacknowledged issue")
			}
			const on = `{"externalBackupAcknowledged":true}`
			h.expect(h.send("PUT", "/api/v1/settings/backup", on, cookieCredential(member)), 403, "forbidden")
			h.expect(h.send("PUT", "/api/v1/settings/backup", on, cookieCredential(admin)), 200, "")
			first := get()
			if !first.ExternalBackupAcknowledged || first.ExternalBackupAcknowledgedAt == "" || first.Version != 2 {
				t.Fatalf("acknowledged settings = %+v", first)
			}
			// Repeating the value keeps the original time.
			h.expect(h.send("PUT", "/api/v1/settings/backup", on, cookieCredential(owner)), 200, "")
			if got := get(); got != first {
				t.Fatalf("repeated acknowledgement = %+v", got)
			}
			if rows := h.audit("backup_settings.updated"); len(rows) != 2 || rows[0].ActorUserID == "" {
				t.Fatalf("audit rows = %+v", rows)
			}
			if raised() {
				t.Fatal("issue remained after acknowledgement")
			}
			events, err := h.core.EventsAfter(t.Context(), 0, 1000)
			if err != nil {
				t.Fatal(err)
			}
			changed := 0
			for _, event := range events {
				if event.Type == health.BackupSettingsChanged {
					changed++
				}
			}
			if changed != 1 {
				t.Fatalf("settings change events = %d", changed)
			}
			h.expect(h.send("PUT", "/api/v1/settings/backup", `{"externalBackupAcknowledged":false}`, cookieCredential(admin)), 200, "")
			if got := get(); got.ExternalBackupAcknowledged || got.ExternalBackupAcknowledgedAt != "" {
				t.Fatalf("withdrawn settings = %+v", got)
			}
			if raised() != postgres {
				t.Fatal("issue did not return")
			}
		})
	}
}

func TestUncleanShutdownMarker(t *testing.T) {
	h := openIdentityApp(t, nil)
	marker := filepath.Join(h.config.StateDir, ".unclean-shutdown")
	exists := func() bool {
		_, err := os.Stat(marker)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		return err == nil
	}
	restart := func() {
		if err := h.core.Close(); err != nil {
			t.Fatal(err)
		}
		h.open()
	}
	start := func() {
		if err := h.core.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	stop := func() {
		if err := h.core.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := h.core.Close(); err != nil {
			t.Fatal(err)
		}
	}
	start()
	if !exists() {
		t.Fatal("no marker while running")
	}
	stop()
	if exists() {
		t.Fatal("marker after a clean shutdown")
	}
	// A crashed process leaves the marker; an intact database raises nothing.
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	h.open()
	if h.core.integrity.Failed() {
		t.Fatal("quick_check failed on an intact database")
	}
	// A start that never became ready keeps the earlier marker.
	restart()
	if !exists() {
		t.Fatal("marker lost without a completed run")
	}
	start()
	// After a failed quick_check the marker stays for the next start.
	var err error
	h.core.integrity, err = store.NewIntegrity(t.Context(), h.config.StateDir, func(context.Context) error { return errors.New("failed quick_check") })
	if err != nil {
		t.Fatal(err)
	}
	if err := h.core.integrity.MarkRunning(h.config.StateDir); err != nil {
		t.Fatal(err)
	}
	stop()
	if !exists() {
		t.Fatal("marker removed after a failed quick_check")
	}
	h.open()
}
