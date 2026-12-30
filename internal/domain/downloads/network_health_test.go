package downloads

import (
	"context"
	"testing"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type reannounceFixture struct{}

func (reannounceFixture) Reannounce(context.Context, dlclient.ClientRef) error { return nil }

func TestReannounceResumesWithRemainingDelay(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	at := now.Add(-3 * time.Second)
	private := true
	row := &ent.Download{CreatedAt: &at, ObservedAt: &now, ReannouncedAt: &at, ReannounceAttempts: 1,
		ClientID: "fixture", Private: &private}
	subject := PolicySubject{reannouncer: reannounceFixture{}}
	obs := &dlclient.Observation{Tracker: dlclient.TrackerUnregistered}
	poll := 2 * time.Second
	step := func(next time.Time, h policy.Health) reannounceStep {
		elapsed := h.ObservationElapsed(next, row.ObservedAt, poll)
		result := advanceReannounce(row, subject, obs, next, elapsed, h)
		row.ObservedAt, row.ReannouncedAt, row.ReannounceAttempts = &next, result.at, result.attempts
		return result
	}
	now = now.Add(time.Hour)
	if got := step(now, policy.Health{NetworkDegraded: true}); got.fire || got.attempts != 1 {
		t.Fatalf("announced during degraded hour: %+v", got)
	}
	now = now.Add(time.Hour)
	if got := step(now, policy.Health{ResumeAt: now}); got.fire || got.attempts != 1 {
		t.Fatalf("announced on first recovery observation: %+v", got)
	}
	now = now.Add(poll)
	if got := step(now, policy.Health{}); got.fire || got.attempts != 1 {
		t.Fatalf("announced before remaining delay elapsed: %+v", got)
	}
	now = now.Add(poll)
	if got := step(now, policy.Health{}); !got.fire || got.attempts != 2 {
		t.Fatalf("did not resume the existing reannounce episode: %+v", got)
	}
}

func TestSeedingUnregisteredClockResumesAfterOutage(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	row := &ent.Download{ObservedAt: &now, UnregisteredSeconds: 4}
	obs := dlclient.Observation{Tracker: dlclient.TrackerUnregistered}
	caps := dlclient.Caps{TrackerStatus: true}
	rule := seeding.Rule{UnregisteredAfter: 6, Action: seeding.ActionRemoveData}
	step := func(next time.Time, h policy.Health) bool {
		stored, eligible := seedingUnregisteredTime(row, obs, caps, next, 2*time.Second, h)
		row.ObservedAt, row.UnregisteredSeconds = &next, stored
		return seeding.Evaluate(rule, seeding.State{UnregisteredSeconds: eligible, InactiveSeconds: -1,
			Seeders: -1, Private: true, Obligation: model.SeedObligation{MinRatio: 2}}).Act
	}
	if removed := step(now.Add(time.Hour), policy.Health{NetworkDegraded: true}); removed || row.UnregisteredSeconds != 4 {
		t.Fatalf("outage advanced seeding clock: %d, removal: %t", row.UnregisteredSeconds, removed)
	}
	recovered := now.Add(2 * time.Hour)
	if removed := step(recovered, policy.Health{ResumeAt: recovered}); removed || row.UnregisteredSeconds != 4 {
		t.Fatalf("recovery advanced seeding clock: %d, removal: %t", row.UnregisteredSeconds, removed)
	}
	if removed := step(recovered.Add(2*time.Second), policy.Health{}); !removed || row.UnregisteredSeconds != 6 {
		t.Fatalf("rule did not resume: %d, removal: %t", row.UnregisteredSeconds, removed)
	}
}
