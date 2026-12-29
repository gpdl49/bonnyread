package evaluate

import (
	"slices"
	"testing"
	"time"
)

// Delay timing (EVL-074, EVL-075). All titles are invented for Bonnyread.

func timing(t *testing.T, c *Compiled, r Release, tg Target, policy *DelayPolicy, window time.Time, mode Mode) Decision {
	t.Helper()
	opt := Options{Mode: mode, Propers: PreferAndUpgrade, Now: now}
	d := evaluate(t, c, r, tg, opt)
	if d.Verdict != Accept {
		t.Fatalf("precondition: %s rejected %v", r.Title, d.Reasons())
	}
	return c.Timing(d, r, tg, policy, window, opt)
}

func delayFinding(t *testing.T, d Decision) Finding {
	t.Helper()
	i := slices.IndexFunc(d.Findings, func(f Finding) bool { return f.Code == Delay })
	if i < 0 {
		t.Fatalf("no Delay finding in %+v", d.Findings)
	}
	return d.Findings[i]
}

func TestDelayDefersUntilWindowPlusDelay(t *testing.T) {
	c := compile(t, hdProfile())
	policy := &DelayPolicy{UsenetDelay: time.Hour, TorrentDelay: 6 * time.Hour}
	web := release("a", "Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha")
	window := now.Add(-10 * time.Minute)

	d := timing(t, c, web, target(), policy, window, RSS)
	if d.Verdict != Deferred || !d.Until.Equal(window.Add(time.Hour)) {
		t.Fatalf("verdict=%s until=%v", d.Verdict, d.Until)
	}
	f := delayFinding(t, d)
	if f.Outcome != Defer || f.Params["protocol"] != "usenet" || f.Params["delaySeconds"] != int64(3600) {
		t.Fatalf("finding %+v", f)
	}
	if !slices.Contains(d.Reasons(), string(Delay)) {
		t.Fatalf("reasons %v", d.Reasons())
	}

	// Once the window has passed, the same candidate is releasable.
	if d := timing(t, c, web, target(), policy, now.Add(-2*time.Hour), Automatic); d.Verdict != Accept {
		t.Fatalf("expired window: %s", d.Verdict)
	}
	// A user's interactive search skips the delay.
	if d := timing(t, c, web, target(), policy, window, Interactive); d.Verdict != Accept {
		t.Fatalf("interactive: %s", d.Verdict)
	}
	// No profile, or a zero delay for the protocol, does not delay.
	if d := timing(t, c, web, target(), nil, window, RSS); d.Verdict != Accept {
		t.Fatalf("no policy: %s", d.Verdict)
	}
	if d := timing(t, c, web, target(), &DelayPolicy{TorrentDelay: time.Hour}, window, RSS); d.Verdict != Accept {
		t.Fatalf("zero usenet delay: %s", d.Verdict)
	}
}

func TestDelayIsPerProtocol(t *testing.T) {
	c := compile(t, hdProfile())
	policy := &DelayPolicy{UsenetDelay: time.Hour, TorrentDelay: 6 * time.Hour}
	torrent := release("t", "Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha")
	torrent.Protocol = "torrent"
	window := now.Add(-2 * time.Hour)
	d := timing(t, c, torrent, target(), policy, window, RSS)
	if d.Verdict != Deferred || !d.Until.Equal(window.Add(6*time.Hour)) {
		t.Fatalf("torrent: %s %v", d.Verdict, d.Until)
	}
}

func TestDelayBypasses(t *testing.T) {
	c := compile(t, hdProfile())
	window := now.Add(-time.Minute)
	remux := release("r", "Lantern.Harbor.2024.1080p.Remux.AVC.DTS-HD.MA-Alpha")
	web := release("w", "Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha")
	atmos := release("m", "Lantern.Harbor.2024.1080p.WEB-DL.ATMOS.H264-Alpha")

	highest := &DelayPolicy{UsenetDelay: time.Hour, BypassIfHighestQuality: true}
	if d := timing(t, c, remux, target(), highest, window, RSS); d.Verdict != Accept || delayFinding(t, d).Params["bypass"] != "highest_quality" {
		t.Fatalf("highest quality: %s %+v", d.Verdict, d.Findings)
	}
	if d := timing(t, c, web, target(), highest, window, RSS); d.Verdict != Deferred {
		t.Fatalf("lower quality bypassed: %s", d.Verdict)
	}
	// The bypass needs the preferred protocol.
	torrentFirst := *highest
	torrentFirst.PreferredProtocol = "torrent"
	if d := timing(t, c, remux, target(), &torrentFirst, window, RSS); d.Verdict != Deferred {
		t.Fatalf("non-preferred protocol bypassed: %s", d.Verdict)
	}

	score := &DelayPolicy{UsenetDelay: time.Hour, BypassIfAboveScore: true, BypassMinScore: 50}
	if d := timing(t, c, atmos, target(), score, window, RSS); d.Verdict != Accept || delayFinding(t, d).Params["bypass"] != "custom_format_score" {
		t.Fatalf("score bypass: %s %+v", d.Verdict, d.Findings)
	}
	if d := timing(t, c, web, target(), score, window, RSS); d.Verdict != Deferred {
		t.Fatalf("low score bypassed: %s", d.Verdict)
	}

	// A PROPER of the file's quality is a revision upgrade and bypasses.
	proper := release("p", "Lantern.Harbor.2024.1080p.WEB-DL.PROPER.H264-Alpha")
	have := target(file("Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha", now.Add(-time.Hour)))
	plain := &DelayPolicy{UsenetDelay: time.Hour}
	if d := timing(t, c, proper, have, plain, window, Automatic); d.Verdict != Accept || delayFinding(t, d).Params["bypass"] != "revision_upgrade" {
		t.Fatalf("revision bypass: %s %+v", d.Verdict, d.Findings)
	}
}

func TestTimingLeavesRejectionsAlone(t *testing.T) {
	c := compile(t, hdProfile())
	r := release("x", "Lantern.Harbor.2024.720p.WEB-DL.H264-Alpha")
	opt := Options{Mode: RSS, Now: now}
	d := evaluate(t, c, r, target(), opt)
	if got := c.Timing(d, r, target(), &DelayPolicy{UsenetDelay: time.Hour}, now, opt); got.Verdict != Reject || len(got.Findings) != len(d.Findings) {
		t.Fatalf("rejection changed: %+v", got)
	}
}

func TestWindowStart(t *testing.T) {
	seen := now
	if got := WindowStart(time.Time{}, seen); !got.Equal(seen) {
		t.Fatal("unknown published time")
	}
	if got := WindowStart(now.Add(-time.Hour), seen); !got.Equal(now.Add(-time.Hour)) {
		t.Fatal("published earlier")
	}
	if got := WindowStart(now.Add(time.Hour), seen); !got.Equal(seen) {
		t.Fatal("published in the future")
	}
}

func TestOnlyProtocolRejectsTheOtherProtocol(t *testing.T) {
	c := compile(t, hdProfile())
	policy := &DelayPolicy{PreferredProtocol: "torrent", OnlyProtocol: true}
	usenet := release("u", "Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha")
	torrent := release("t", "Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha")
	torrent.Protocol = "torrent"
	for _, mode := range []Mode{RSS, Interactive} {
		d := timing(t, c, usenet, target(), policy, now, mode)
		i := slices.IndexFunc(d.Findings, func(f Finding) bool { return f.Code == ProtocolNotAllowed })
		if d.Verdict != Reject || i < 0 || d.Findings[i].Params["allowed"] != "torrent" {
			t.Fatalf("%s: usenet under only_torrent = %s %+v", mode, d.Verdict, d.Findings)
		}
		if d := timing(t, c, torrent, target(), policy, now, mode); d.Verdict != Accept {
			t.Fatalf("%s: torrent under only_torrent = %s %+v", mode, d.Verdict, d.Findings)
		}
	}
	// only_usenet is the zero preferred protocol with OnlyProtocol set.
	if d := timing(t, c, torrent, target(), &DelayPolicy{OnlyProtocol: true}, now, RSS); d.Verdict != Reject {
		t.Fatalf("torrent under only_usenet = %s", d.Verdict)
	}
}
