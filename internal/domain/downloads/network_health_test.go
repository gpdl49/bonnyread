package downloads

import (
	"context"
	"testing"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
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
