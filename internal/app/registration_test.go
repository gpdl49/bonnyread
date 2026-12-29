package app

import (
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/schedule"
)

func TestLateRegistrationPreventsAppStart(t *testing.T) {
	app, err := Open(t.Context(), identityConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Error(err)
		}
	})
	const key = "system:late-registration-test"
	if err := app.registrar.Schedule(schedule.Def{Key: key}); err == nil {
		t.Fatal("registered a schedule after freeze")
	}
	if err := app.Start(t.Context()); err == nil || !strings.Contains(err.Error(), key) {
		t.Fatalf("Start: %v, want late registration error for %s", err, key)
	}
	if app.started.Load() || app.nodeStop != nil || app.tailerStop != nil || app.schedulerStop != nil {
		t.Fatal("Start launched background work after a registration error")
	}
}
