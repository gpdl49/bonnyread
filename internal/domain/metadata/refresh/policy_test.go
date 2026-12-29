package refresh

import (
	"testing"
	"time"
)

func TestTVIntervals(t *testing.T) {
	now := time.Date(2030, 6, 1, 12, 0, 0, 0, time.UTC)
	recent, old := now.Add(-10*day), now.Add(-90*day)
	for _, test := range []struct {
		name   string
		facts  TVFacts
		policy Policy
		want   time.Duration
	}{
		{"continuing", TVFacts{}, TVContinuing, day},
		{"continuing with an aired TBA episode", TVFacts{PendingTitle: true}, TVContinuing, 6 * time.Hour},
		{"ended long ago", TVFacts{Ended: true, LastAired: &old}, TVEnded, 30 * day},
		{"ended with a recent episode", TVFacts{Ended: true, LastAired: &recent}, TVEnded, 7 * day},
		{"ended without air dates", TVFacts{Ended: true}, TVEnded, 30 * day},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := TVPolicy(test.facts); got != test.policy {
				t.Errorf("policy = %s, want %s", got, test.policy)
			}
			if got := TVInterval(test.facts, now); got != test.want {
				t.Errorf("interval = %s, want %s", got, test.want)
			}
		})
	}
	if Floor(TVContinuing) != 6*time.Hour || Floor(TVEnded) != 0 {
		t.Error("floors differ from MET-072")
	}
}

func TestMovieInterval(t *testing.T) {
	now := time.Date(2030, 6, 1, 0, 0, 0, 0, time.UTC)
	if got := MovieInterval([]time.Time{now.Add(20 * day)}, now); got != 30*day {
		t.Errorf("upcoming release: %s", got)
	}
	if got := MovieInterval([]time.Time{now.Add(-200 * day)}, now); got != 90*day {
		t.Errorf("old release: %s", got)
	}
}

func TestNextDueJitterAndTermsCap(t *testing.T) {
	now := time.Date(2030, 6, 1, 0, 0, 0, 0, time.UTC)
	low := NextDue(10*day, now, nil, func() float64 { return 0 })
	high := NextDue(10*day, now, nil, func() float64 { return 0.999999 })
	if low != now.Add(9*day) || high.Before(now.Add(11*day-time.Second)) || high.After(now.Add(11*day)) {
		t.Fatalf("jitter range = %s .. %s", low, high)
	}
	deadline := now.Add(10 * day)
	if got := NextDue(30*day, now, &deadline, func() float64 { return 0.5 }); !got.Equal(now.Add(3 * day)) {
		t.Fatalf("capped due = %s, want deadline − 7 days", got)
	}
	past := now.Add(2 * day)
	if got := NextDue(30*day, now, &past, func() float64 { return 0.5 }); !got.Equal(now) {
		t.Fatalf("due past the deadline margin = %s, want now", got)
	}
}

func TestBackoff(t *testing.T) {
	want := []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour}
	for i, w := range want {
		if got := Backoff(i + 1); got != w {
			t.Errorf("Backoff(%d) = %s, want %s", i+1, got, w)
		}
	}
	if Backoff(50) != day {
		t.Error("backoff is not capped at a day")
	}
}

func TestPendingTitle(t *testing.T) {
	for name, want := range map[string]bool{"": true, " tba ": true, "TBD": true, "Pilot": false} {
		if PendingTitle(name) != want {
			t.Errorf("PendingTitle(%q) != %t", name, want)
		}
	}
}
