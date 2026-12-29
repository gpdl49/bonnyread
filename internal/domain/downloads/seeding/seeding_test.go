package seeding

import (
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestMetPerMode(t *testing.T) {
	both := func(mode string) model.SeedObligation {
		return model.SeedObligation{Mode: mode, MinRatio: 1, MinSeconds: 3600}
	}
	for _, tc := range []struct {
		name    string
		o       model.SeedObligation
		ratio   float64
		seconds int64
		want    bool
	}{
		{"or: neither", both(model.SeedRatioOrTime), 0.5, 60, false},
		{"or: ratio", both(model.SeedRatioOrTime), 1, 60, true},
		{"or: time", both(model.SeedRatioOrTime), 0.1, 3600, true},
		{"and: ratio only", both(model.SeedRatioAndTime), 2, 60, false},
		{"and: time only", both(model.SeedRatioAndTime), 0.5, 7200, false},
		{"and: both", both(model.SeedRatioAndTime), 1, 3600, true},
		{"time: ratio ignored", both(model.SeedTimeOnly), 5, 60, false},
		{"time: met", both(model.SeedTimeOnly), 0, 3600, true},
		{"or: ratio only obligation", model.SeedObligation{Mode: model.SeedRatioOrTime, MinRatio: 1}, 0.9, 1 << 40, false},
		{"or: no obligation", model.SeedObligation{Mode: model.SeedRatioOrTime}, 0, 0, true},
		{"and: time component unset", model.SeedObligation{Mode: model.SeedRatioAndTime, MinRatio: 0.5}, 0.5, 0, true},
		{"time: unset", model.SeedObligation{Mode: model.SeedTimeOnly, MinRatio: 3}, 0, 0, true},
		{"unknown mode is ratio_or_time", model.SeedObligation{MinRatio: 1, MinSeconds: 10}, 0, 10, true},
	} {
		if got := Met(tc.o, tc.ratio, tc.seconds); got != tc.want {
			t.Errorf("%s: Met = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRemain(t *testing.T) {
	o := model.SeedObligation{Mode: model.SeedRatioAndTime, MinRatio: 1.5, MinSeconds: 600}
	if got := Remain(o, 0.5, 100); got.Ratio != 1 || got.Seconds != 500 {
		t.Fatalf("remaining = %+v", got)
	}
	if got := Remain(o, 2, 700); got != (Remaining{}) {
		t.Fatalf("met obligation has remaining %+v", got)
	}
	o.Mode = model.SeedTimeOnly
	if got := Remain(o, 0, 0); got.Ratio != 0 || got.Seconds != 600 {
		t.Fatalf("time-only remaining = %+v", got)
	}
}

func TestCaptureUsesIndexerValuesThenDefaults(t *testing.T) {
	defaults := Defaults{Mode: model.SeedRatioAndTime, MinRatio: 1, MinSeconds: 259200}
	if got := Capture(nil, defaults); got != (model.SeedObligation{Mode: model.SeedRatioAndTime, MinRatio: 1, MinSeconds: 259200, Source: "default"}) {
		t.Fatalf("defaults = %+v", got)
	}
	policy := PolicyFromAttributes(map[string]string{"minimumratio": "0.8", "minimumseedtime": "172800"})
	if got := Capture(policy, defaults); got != (model.SeedObligation{Mode: model.SeedRatioAndTime, MinRatio: 0.8, MinSeconds: 172800, Source: "indexer"}) {
		t.Fatalf("indexer = %+v", got)
	}
	partial := PolicyFromAttributes(map[string]string{"minimumseedtime": "3600", "minimumratio": "bogus"})
	if got := Capture(partial, Defaults{Mode: "invalid", MinRatio: 2}); got != (model.SeedObligation{Mode: model.SeedRatioOrTime, MinRatio: 2, MinSeconds: 3600, Source: "indexer"}) {
		t.Fatalf("partial = %+v", got)
	}
	for _, attributes := range []map[string]string{nil, {"minimumratio": "-1"}, {"minimumseedtime": "NaN"}, {"minimumratio": "NaN"}} {
		if policy := PolicyFromAttributes(attributes); policy != nil {
			t.Fatalf("%v produced %+v", attributes, policy)
		}
	}
}

func TestAdvanceClock(t *testing.T) {
	poll := 2 * time.Second
	clock := Clock{}
	clock = Advance(clock, true, 10, 2*time.Second, poll)
	if clock.NoProgressSeconds != 2 || clock.MarkBytes != 0 {
		t.Fatalf("stalled poll = %+v", clock)
	}
	// An outage gap counts at most twice the poll interval.
	clock = Advance(clock, true, 10, time.Hour, poll)
	if clock.NoProgressSeconds != 6 {
		t.Fatalf("outage gap = %+v", clock)
	}
	// Paused or queued torrents freeze the clock.
	clock = Advance(clock, false, 10, 2*time.Second, poll)
	if clock.NoProgressSeconds != 6 {
		t.Fatalf("frozen clock = %+v", clock)
	}
	// Growth below the minimum does not reset; growth at the minimum does.
	clock = Advance(clock, true, MinProgressBytes-1, 2*time.Second, poll)
	if clock.NoProgressSeconds != 8 {
		t.Fatalf("small growth = %+v", clock)
	}
	clock = Advance(clock, true, MinProgressBytes, 2*time.Second, poll)
	if clock != (Clock{MarkBytes: MinProgressBytes}) {
		t.Fatalf("progress did not reset the clock: %+v", clock)
	}
	clock = Advance(clock, true, 5, 2*time.Second, poll)
	if clock.MarkBytes != 5 || clock.NoProgressSeconds != 2 {
		t.Fatalf("lowered counter = %+v", clock)
	}
}
