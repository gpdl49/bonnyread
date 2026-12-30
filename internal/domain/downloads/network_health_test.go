package downloads

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/extract"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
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

func TestBlackholeMaximumAgeWaitsForRecovery(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	p := policy.Policy{ID: "fixture-max-age", Name: "Fixture max age", Condition: policy.MaxAge,
		Enabled: true, Scope: policy.Scope{Blackhole: true}, AfterSeconds: 10, Action: policy.Fail}
	if err := db.Transact(ctx, func(tx *store.Tx) error {
		return ReplacePolicies(ctx, tx, []policy.Policy{p}, false)
	}); err != nil {
		t.Fatal(err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	sec, nsec := id.Time().UnixTime()
	now := time.Unix(sec, nsec).Add(time.Hour)
	row := &ent.Download{ID: id.String(), Phase: download.PhaseDownloading}
	degraded := true
	var got nzbfast.Observation
	var next string
	work := &Submission{store: db, poll: time.Second, clock: func() time.Time { return now },
		degraded: func(context.Context, *ent.Download) bool { return degraded },
		record: func(_ context.Context, _ *ent.Download, observation nzbfast.Observation, action string, _ time.Duration) error {
			got, next = observation, action
			return nil
		}}
	if err := work.blackholeWaiting(ctx, row, id); err != nil {
		t.Fatal(err)
	}
	if got.Phase != "downloading" || next != "observe" {
		t.Fatalf("expired blackhole during outage: %+v, next %s", got, next)
	}
	degraded = false
	if err := work.blackholeWaiting(ctx, row, id); err != nil {
		t.Fatal(err)
	}
	if got.Phase != "failed" || got.Detail != "max_age" || next != "" {
		t.Fatalf("expired blackhole after recovery: %+v, next %s", got, next)
	}
}

func TestExtractionIORetryKeepsItsRemainingAttemptsDuringOutage(t *testing.T) {
	queued := false
	work := &StagingAttempt{
		degraded: func(context.Context, *ent.Download) bool { return true },
		complete: func(_ context.Context, change func(*store.Tx) error) error { return change(nil) },
		enqueue: func(_ context.Context, _ *store.Tx, action string, _ *string, delay time.Duration) error {
			if action != ExtractAction || delay != extract.RetryDelays[0] {
				t.Fatalf("outage retry %s after %s", action, delay)
			}
			queued = true
			return nil
		},
	}
	row := &ent.Download{ExtractAttempts: int64(len(extract.RetryDelays))}
	if err := work.extractFailed(t.Context(), row, errors.New("fixture disk I/O failure")); err != nil {
		t.Fatal(err)
	}
	if !queued {
		t.Fatal("degraded extraction consumed its retry budget")
	}
}
