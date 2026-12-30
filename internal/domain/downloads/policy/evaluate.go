package policy

import (
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
)

// Timing carries the wall-clock facts behind the max_age, import_blocked
// and extract_failed conditions.
type Timing struct {
	Now       time.Time
	GrabbedAt time.Time
	Health    Health
	// Downloading is true while the download is in phase downloading:
	// only then do the observed clocks fire.
	Downloading bool
	// BlockedSince is set while the download is in import_blocked.
	BlockedSince *time.Time
	// ReasonClass is the import_blocked reason class (DLD-084).
	ReasonClass string
	// ExtractReason is true when the block came from extraction (DLD-073).
	ExtractReason bool
}

func (t Timing) frozen(condition Condition, action Action) bool {
	if !t.Health.Degraded() {
		return false
	}
	switch condition {
	case MaxAge:
		return action == Fail || action == Stop
	case ImportBlocked, ExtractFailed:
		return false
	default:
		return true
	}
}

// Elapsed returns the seconds a condition has held, or -1 when it does not
// apply now.
func (t Timing) Elapsed(p Policy, c Clocks) int64 {
	switch p.Condition {
	case MaxAge:
		if t.GrabbedAt.IsZero() {
			return -1
		}
		return seconds(t.Now.Sub(t.GrabbedAt))
	case ImportBlocked:
		if t.BlockedSince == nil || (p.Params.ReasonClass != "" && p.Params.ReasonClass != t.ReasonClass) {
			return -1
		}
		return seconds(t.Now.Sub(*t.BlockedSince))
	case ExtractFailed:
		if t.BlockedSince == nil || !t.ExtractReason {
			return -1
		}
		return seconds(t.Now.Sub(*t.BlockedSince))
	default:
		if !t.Downloading {
			return -1
		}
		return c.Value(p.Condition)
	}
}

func seconds(d time.Duration) int64 {
	if d < 0 {
		return 0
	}
	return int64(d / time.Second)
}

// Episodes records which conditions already acted in their current episode,
// so notify, stop, relabel and simulated actions happen once per episode
// (DLD-057). An episode ends when its clock resets.
type Episodes map[Condition]bool

// Reset ends the episodes whose condition no longer holds.
func (e Episodes) Reset(c Clocks, t Timing) Episodes {
	out := Episodes{}
	for condition, fired := range e {
		if !fired {
			continue
		}
		if t.frozen(condition, Notify) {
			out[condition] = true
			continue
		}
		probe := Policy{Condition: condition}
		if condition == ImportBlocked {
			// Any reason class keeps the episode while still blocked.
			probe.Params.ReasonClass = ""
		}
		if t.Elapsed(probe, c) > 0 {
			out[condition] = true
		}
	}
	return out
}

// Decision is one action the caller must perform, or record as
// DownloadEvent{type=would_<action>} when Simulated (DLD-060).
type Decision struct {
	Policy    Policy
	Condition Condition
	Action    Action
	// Simulated decisions have no side effects: no client call, phase
	// change, blocklist or search intent.
	Simulated bool
	// Elapsed is the condition's clock when it fired.
	Elapsed int64
}

// EventType is the DownloadEvent type for a decision.
func (d Decision) EventType() string {
	if d.Simulated {
		return "would_" + string(d.Action)
	}
	return "policy_" + string(d.Action)
}

// Result is an evaluation outcome.
type Result struct {
	Decisions []Decision
	Episodes  Episodes
}

// Fail returns the real fail decision, if any.
func (r Result) Fail() (Decision, bool) {
	for _, d := range r.Decisions {
		if d.Action == Fail && !d.Simulated {
			return d, true
		}
	}
	return Decision{}, false
}

// Evaluate fires each selected policy whose clock reached after_seconds
// (DLD-056) and returns the decisions in condition order. A real fail wins:
// no other real action is returned with it. Every action, simulated or
// not, acts once per episode; stop also respects stoppedByPolicy.
// simulate is the global simulate switch (DLD-060).
func Evaluate(sel Selection, c Clocks, t Timing, episodes Episodes, stoppedByPolicy, simulate bool) Result {
	next := episodes.Reset(c, t)
	var decisions []Decision
	failed := false
	for _, condition := range Conditions {
		p, ok := sel[condition]
		if !ok || t.frozen(condition, p.Action) {
			continue
		}
		elapsed := t.Elapsed(p, c)
		if elapsed < 0 || elapsed < p.AfterSeconds || (elapsed == 0 && p.AfterSeconds == 0 && condition != ImportBlocked && condition != ExtractFailed) {
			continue
		}
		if next[condition] {
			continue
		}
		simulated := simulate || p.Simulate
		if !simulated {
			if failed {
				continue
			}
			if p.Action == Stop && stoppedByPolicy {
				continue
			}
		}
		decisions = append(decisions, Decision{Policy: p, Condition: condition, Action: p.Action, Simulated: simulated, Elapsed: elapsed})
		if p.Action == Fail && !simulated {
			failed = true
			continue
		}
		next[condition] = true
	}
	if failed {
		// A failing download keeps no other real action.
		kept := decisions[:0]
		for _, d := range decisions {
			if d.Simulated || d.Action == Fail {
				kept = append(kept, d)
			}
		}
		decisions = kept
	}
	return Result{Decisions: decisions, Episodes: next}
}

// FailOptions resolves a fail decision's action params against the DLD-058
// default disposition.
func FailOptions(p Policy, d Download) ActionParams {
	params := p.ActionParams
	if params.ClientDisposition == DispositionDefault {
		params.ClientDisposition = DefaultDisposition(d.Protocol, d.Private)
	}
	return params
}

// Immediate is a condition that fails a download without a policy
// (DLD-055). The reason is the typed failure reason.
func Immediate(obs dlclient.Observation, filesKnown bool) (reason string, ok bool) {
	switch {
	case obs.FailReason == dlclient.FailEncrypted:
		return "encrypted", true
	case obs.FailReason != dlclient.FailNone:
		return string(obs.FailReason), true
	case obs.Done && filesKnown && obs.Wanted == 0 && obs.Total > 0:
		return "all_files_skipped", true
	default:
		return "", false
	}
}

// Running describes one running clock and the threshold of the policy that
// would fire it, for the queue API (DLD-061).
type Running struct {
	Condition    Condition
	Seconds      int64
	AfterSeconds int64
	Action       Action
	Simulate     bool
}

// RunningClocks lists the selected conditions that currently hold.
func RunningClocks(sel Selection, c Clocks, t Timing, simulate bool) []Running {
	var out []Running
	for _, condition := range Conditions {
		p, ok := sel[condition]
		if !ok {
			continue
		}
		elapsed := t.Elapsed(p, c)
		if elapsed <= 0 {
			continue
		}
		out = append(out, Running{Condition: condition, Seconds: elapsed, AfterSeconds: p.AfterSeconds, Action: p.Action, Simulate: simulate || p.Simulate})
	}
	return out
}
