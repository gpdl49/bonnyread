package evaluate

import (
	"slices"
	"time"
)

// DelayPolicy is the resolved delay profile of a slot (EVL-073, PRF-073).
// The zero value has no delay.
type DelayPolicy struct {
	// PreferredProtocol is "usenet" or "torrent"; empty means usenet.
	PreferredProtocol string
	// OnlyProtocol rejects releases of the other protocol (PCD
	// only_usenet/only_torrent, EVL-073), in every search mode.
	OnlyProtocol           bool
	UsenetDelay            time.Duration
	TorrentDelay           time.Duration
	BypassIfHighestQuality bool
	BypassIfAboveScore     bool
	BypassMinScore         int
}

// PreferTorrent reports the rank key's protocol preference (EVL-081).
func (p *DelayPolicy) PreferTorrent() bool {
	return p != nil && p.PreferredProtocol == "torrent"
}

func (p *DelayPolicy) delay(protocol string) time.Duration {
	if protocol == "torrent" {
		return p.TorrentDelay
	}
	return p.UsenetDelay
}

func (p *DelayPolicy) preferred(protocol string) bool {
	want := p.PreferredProtocol
	if want == "" {
		want = "usenet"
	}
	return protocol == want
}

// ProtocolNotAllowed rejects a release whose protocol the delay profile
// excludes (only_usenet or only_torrent, EVL-073).
const ProtocolNotAllowed Code = "ProtocolNotAllowed"

func (p *DelayPolicy) allowed() string {
	if p.PreferredProtocol == "" {
		return "usenet"
	}
	return p.PreferredProtocol
}

// Deferred is the verdict of an acceptable candidate that is held until
// Decision.Until (stage 5c, 04-evaluation §1 "Decision").
const Deferred Verdict = "defer"

// Timing runs stage 5c for an accepted decision (EVL-074, EVL-075): an
// automatic search or RSS candidate is deferred until windowStart plus the
// protocol's delay, unless the delay is bypassed. windowStart is the hold
// window of the slot: the earliest of the published and first-seen times
// over its acceptable candidates, kept across runs on the holds. A user's
// interactive search skips the delay. Rejected decisions are returned
// unchanged.
func (c *Compiled) Timing(d Decision, release Release, target Target, policy *DelayPolicy, windowStart time.Time, opt Options) Decision {
	if d.Verdict != Accept || policy == nil {
		return d
	}
	if policy.OnlyProtocol && !policy.preferred(release.Protocol) {
		d.Verdict = Reject
		d.Findings = append(d.Findings, Finding{Stage: StageTiming, Code: ProtocolNotAllowed, Outcome: Fail,
			Params: map[string]any{"protocol": release.Protocol, "allowed": policy.allowed()}})
		return d
	}
	if opt.Mode == Interactive {
		return d
	}
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	delay := policy.delay(release.Protocol)
	params := map[string]any{"protocol": release.Protocol, "delaySeconds": int64(delay / time.Second)}
	if delay <= 0 {
		return withFinding(d, opt, Finding{Stage: StageTiming, Code: Delay, Outcome: Pass, Params: params})
	}
	if bypass := c.delayBypass(d, release, target, policy, opt); bypass != "" {
		params["bypass"] = bypass
		// A bypass is always reported: it explains why a delayed slot grabbed
		// at once.
		d.Findings = append(d.Findings, Finding{Stage: StageTiming, Code: Delay, Outcome: Pass, Params: params})
		return d
	}
	until := windowStart.Add(delay)
	params["windowStart"] = windowStart.UTC()
	params["until"] = until.UTC()
	if !opt.Now.Before(until) {
		return withFinding(d, opt, Finding{Stage: StageTiming, Code: Delay, Outcome: Pass, Params: params})
	}
	d.Verdict, d.Until = Deferred, until
	d.Findings = append(d.Findings, Finding{Stage: StageTiming, Code: Delay, Outcome: Defer, Params: params})
	return d
}

func withFinding(d Decision, opt Options, f Finding) Decision {
	if opt.Explain {
		d.Findings = append(d.Findings, f)
	}
	return d
}

// delayBypass applies Sonarr DelaySpecification's bypasses in its order
// (EVL-074) and names the one that applies.
func (c *Compiled) delayBypass(d Decision, release Release, target Target, policy *DelayPolicy, opt Options) string {
	if !policy.preferred(release.Protocol) {
		return ""
	}
	if opt.Propers == PreferAndUpgrade || opt.Propers == "" {
		holders := slices.Clone(target.Incumbents)
		if target.Season != nil {
			for _, episode := range target.Season.Episodes {
				if slices.Contains(d.Gain, episode.Episode) {
					holders = append(holders, episode.Incumbents...)
				}
			}
		}
		for _, holder := range holders {
			if holder.Kind == File && IsRevisionUpgrade(holder.Quality, d.Quality) {
				return "revision_upgrade"
			}
		}
	}
	if policy.BypassIfHighestQuality && c.lastAllowed >= 0 && c.QualityIndex(d.Quality.Quality) >= c.lastAllowed {
		return "highest_quality"
	}
	if policy.BypassIfAboveScore && d.Score >= policy.BypassMinScore {
		return "custom_format_score"
	}
	return ""
}

// WindowStart is the hold window start of one candidate (EVL-075): its
// published time, or the time it was first seen when that is earlier or
// the published time is unknown.
func WindowStart(published, firstSeen time.Time) time.Time {
	if published.IsZero() || firstSeen.Before(published) {
		return firstSeen
	}
	return published
}
