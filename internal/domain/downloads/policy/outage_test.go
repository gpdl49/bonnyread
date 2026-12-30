package policy

import (
	"testing"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
)

func TestObservedConditionsResumeAfterOutage(t *testing.T) {
	for _, condition := range []Condition{NoProgress, Metadata, Unregistered, SlowSpeed, SlowETA, NoSeeders} {
		t.Run(string(condition), func(t *testing.T) {
			obs := dlclient.Observation{State: dlclient.StateDownloading, ETA: time.Hour,
				Tracker: dlclient.TrackerUnregistered, Seeders: 0}
			if condition == Metadata {
				obs.State = dlclient.StateMetadata
			}
			selected := Selection{condition: Policy{Condition: condition, AfterSeconds: 6, Action: Fail,
				Params:       Params{MinSpeed: 10, WindowSeconds: 2, MaxETA: 60},
				ActionParams: ActionParams{Blocklist: true, Search: true, ClientDisposition: DispositionRemoveData}}}
			now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
			poll := 2 * time.Second
			previous := now
			var clocks Clocks
			observe := func(after time.Duration, health Health) Result {
				now = now.Add(after)
				clocks = Advance(clocks, Step{Obs: obs, Caps: torrentCaps,
					Elapsed: health.ObservationElapsed(now, &previous, poll), Poll: poll, Health: health}, selected)
				previous = now
				return Evaluate(selected, clocks, Timing{Now: now, Downloading: true, Health: health}, nil, false, false)
			}
			if result := observe(poll, Health{}); len(result.Decisions) != 0 || clocks.Value(condition) != 2 {
				t.Fatalf("first observation: clock = %d, decisions = %+v", clocks.Value(condition), result.Decisions)
			}
			if result := observe(time.Hour, Health{NetworkDegraded: true}); len(result.Decisions) != 0 || clocks.Value(condition) != 2 {
				t.Fatalf("outage: clock = %d, decisions = %+v", clocks.Value(condition), result.Decisions)
			}
			// The next observation is from a restarted worker still in the
			// outage. It has the persisted clocks and obtains fresh health.
			if result := observe(time.Hour, Health{ClientDegraded: true}); len(result.Decisions) != 0 || clocks.Value(condition) != 2 {
				t.Fatalf("restart: clock = %d, decisions = %+v", clocks.Value(condition), result.Decisions)
			}
			resume := now.Add(poll)
			if result := observe(poll, Health{ResumeAt: resume}); len(result.Decisions) != 0 || clocks.Value(condition) != 2 {
				t.Fatalf("recovery: clock = %d, decisions = %+v", clocks.Value(condition), result.Decisions)
			}
			if result := observe(poll, Health{ResumeAt: resume}); len(result.Decisions) != 0 || clocks.Value(condition) != 4 {
				t.Fatalf("first healthy interval: clock = %d, decisions = %+v", clocks.Value(condition), result.Decisions)
			}
			result := observe(poll, Health{ResumeAt: resume})
			if decision, ok := result.Fail(); !ok || decision.Condition != condition || decision.Elapsed != 6 ||
				!decision.Policy.ActionParams.Blocklist || !decision.Policy.ActionParams.Search {
				t.Fatalf("policy did not resume at the original threshold: %+v", result)
			}
		})
	}
}

func TestMaximumAgeKeepsWallTimeWhileFailureWaitsForRecovery(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	sel := Selection{MaxAge: Policy{Condition: MaxAge, AfterSeconds: 10, Action: Fail}}
	timing := Timing{Now: now, GrabbedAt: now.Add(-time.Hour), Health: Health{NetworkDegraded: true}}
	if got := Evaluate(sel, Clocks{}, timing, nil, false, false); len(got.Decisions) != 0 {
		t.Fatalf("max_age acted while degraded: %+v", got)
	}
	timing.Health = Health{}
	got, ok := Evaluate(sel, Clocks{}, timing, nil, false, false).Fail()
	if !ok || got.Elapsed != 3600 {
		t.Fatalf("max_age after recovery = %+v, want wall-clock failure", got)
	}
	for _, condition := range []Condition{ImportBlocked, ExtractFailed} {
		policies := Selection{condition: Policy{Condition: condition, AfterSeconds: 10, Action: Notify}}
		timing.Health = Health{ClientDegraded: true}
		start := now.Add(-time.Hour)
		timing.BlockedSince, timing.ExtractReason = &start, true
		if got := Evaluate(policies, Clocks{}, timing, nil, false, false); len(got.Decisions) != 1 || got.Decisions[0].Elapsed != 3600 {
			t.Fatalf("%s lost wall time: %+v", condition, got)
		}
	}
}

func TestObservationElapsedClampsLongGaps(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	previous := now.Add(-time.Hour)
	poll := 2 * time.Second
	health := Health{}
	if got := health.ObservationElapsed(now, &previous, poll); got != 2*poll {
		t.Fatalf("long gap credited %s, want %s", got, 2*poll)
	}
	if got := health.ObservationElapsed(now.Add(poll), &now, poll); got != poll {
		t.Fatalf("normal interval after waking credited %s, want %s", got, poll)
	}
}

func TestStallClocksAdvanceWhenEveryPollIsLate(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	poll := 2 * time.Second
	sel := Selection{NoProgress: Policy{Condition: NoProgress, Action: Fail, AfterSeconds: 12}}
	var clocks Clocks
	for i := 1; i <= 3; i++ {
		prev := now
		now = now.Add(10 * time.Second)
		elapsed := (Health{}).ObservationElapsed(now, &prev, poll)
		clocks = Advance(clocks, Step{Obs: dlclient.Observation{State: dlclient.StateDownloading}, Caps: torrentCaps,
			Elapsed: elapsed, Poll: poll}, sel)
		_, failed := Evaluate(sel, clocks, Timing{Now: now, Downloading: true}, nil, false, false).Fail()
		if clocks.NoProgress != int64(4*i) || failed != (i == 3) {
			t.Fatalf("late poll %d: clock %d, failed %t", i, clocks.NoProgress, failed)
		}
	}
}
