package app

import (
	"testing"
	"time"

	backupservice "github.com/gpdl49/bonnyread/internal/platform/backup/service"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
)

func TestLoopbackOnly(t *testing.T) {
	for _, tc := range []struct {
		listen, origin string
		want           bool
	}{
		{"", "", true},
		{"127.0.0.1:7979", "http://127.0.0.1:7979", true},
		{"[::1]:7979", "http://localhost:7979", true},
		{"0.0.0.0:7979", "http://127.0.0.1:7979", false},
		{":7979", "http://127.0.0.1:7979", false},
		{"192.168.1.5:7979", "http://192.168.1.5:7979", false},
		// A local reverse proxy publishes the server on another origin.
		{"127.0.0.1:7979", "https://bonnyread.example", false},
	} {
		if got := loopbackOnly(tc.listen, tc.origin); got != tc.want {
			t.Errorf("loopbackOnly(%q, %q) = %t, want %t", tc.listen, tc.origin, got, tc.want)
		}
	}
}

func TestBackupScheduleKeepsSlotAlignment(t *testing.T) {
	for every, want := range map[time.Duration]string{
		7 * 24 * time.Hour: "0 0 * * 1", 24 * time.Hour: "0 0 * * *", 6 * time.Hour: "0 */6 * * *",
		15 * time.Minute: "*/15 * * * *", 7 * time.Minute: "7m0s",
	} {
		if def := backupservice.ScheduleDef(every); def.Spec != want {
			t.Errorf("backup every %s: spec %q, want %q", every, def.Spec, want)
		}
	}
}

func TestAuditPruneScheduleIsFixedUTC(t *testing.T) {
	var def schedule.Def
	for _, candidate := range (&App{}).systemSchedules() {
		if candidate.Key == "system:audit.prune" {
			def = candidate
		}
	}
	spec, err := schedule.ParseSpec(def.SpecKind, def.Spec, def.TZ, "Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	before := time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)
	if got, _ := spec.Next(before, def.Key, def.JitterPct); !got.Equal(time.Date(2026, 12, 14, 3, 30, 0, 0, time.UTC)) {
		t.Fatalf("next run %s", got)
	}
}
