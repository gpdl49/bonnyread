package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
)

var failUnregistered = policy.Policy{ID: "gone", Name: "Gone", Enabled: true, Priority: 1, Condition: policy.Unregistered,
	AfterSeconds: 2, Action: policy.Fail, ActionParams: policy.ActionParams{Blocklist: true}}

func shortReannounceLoop(t *testing.T, limit int64) {
	t.Helper()
	interval, max := downloads.ReannounceInterval, downloads.ReannounceLimit
	downloads.ReannounceInterval, downloads.ReannounceLimit = time.Millisecond, limit
	t.Cleanup(func() { downloads.ReannounceInterval, downloads.ReannounceLimit = interval, max })
}

// A new private torrent its tracker reports unregistered is reannounced
// before the unregistered clock may run; once the tracker knows it, nothing
// fails (DLD-102).
func TestTorrentReannounceLoopHoldsUnregisteredClock(t *testing.T) {
	shortReannounceLoop(t, 50)
	s := newSeedingHarness(t, nil, boolPointer(true), nil)
	setPolicies(t, s, false, failUnregistered)
	s.fake.SetState("downloading", 0.2, 600)
	s.fake.RegisterAfter(3)
	s.fake.SetTracker(&qbtest.Tracker{Status: 4, Message: "Unregistered torrent"})
	waitUntil(t, s.ctx, func() bool { return s.fake.Reannounces() >= 3 })
	time.Sleep(3 * workflow.ObservationDelay)
	row := s.row()
	if row.Phase != download.PhaseDownloading || row.UnregisteredSeconds != 0 || row.ReannounceAttempts < 3 || row.ReannouncedAt == nil {
		t.Fatalf("after the loop: phase=%s unregistered=%d attempts=%d", row.Phase, row.UnregisteredSeconds, row.ReannounceAttempts)
	}
	if n := len(s.events("policy_fail")); n != 0 {
		t.Fatalf("policy failed %d times during the reannounce loop", n)
	}
}

// When the loop runs out, the unregistered clock starts and the policy
// fails the download (DLD-102, DLD-057).
func TestTorrentReannounceLoopEndsThenUnregisteredFails(t *testing.T) {
	shortReannounceLoop(t, 3)
	s := newSeedingHarness(t, nil, boolPointer(true), nil)
	setPolicies(t, s, false, failUnregistered)
	s.fake.SetState("downloading", 0.2, 600)
	s.fake.SetTracker(&qbtest.Tracker{Status: 4, Message: "Unregistered torrent"})
	row := s.waitFor(func(row *ent.Download) bool { return row.Phase == download.PhaseFailed })
	// The final reannounce runs in its own client action job.
	waitUntil(t, s.ctx, func() bool { return s.fake.Reannounces() >= 3 })
	if calls := s.fake.Reannounces(); row.Detail != "unregistered" || row.ReannounceAttempts != 3 || calls != 3 {
		t.Fatalf("failure = %s attempts=%d reannounces=%d", row.Detail, row.ReannounceAttempts, calls)
	}
}

// Public torrents are not reannounced: the clock runs at once.
func TestTorrentPublicUnregisteredNotReannounced(t *testing.T) {
	shortReannounceLoop(t, 50)
	s := newSeedingHarness(t, nil, boolPointer(false), nil)
	setPolicies(t, s, false, failUnregistered)
	s.fake.SetState("downloading", 0.2, 600)
	s.fake.SetTracker(&qbtest.Tracker{Status: 4, Message: "Unregistered torrent"})
	row := s.waitFor(func(row *ent.Download) bool { return row.Phase == download.PhaseFailed })
	if row.Detail != "unregistered" || s.fake.Reannounces() != 0 || row.ReannounceAttempts != 0 {
		t.Fatalf("public failure = %s reannounces=%d", row.Detail, s.fake.Reannounces())
	}
}

// While seeding, a tracker that unregistered the torrent voids the
// obligation; linked data is removed without its data even when the client
// removes data by default (DLD-101).
func TestTorrentSeedingUnregisteredVoidsObligation(t *testing.T) {
	after := downloads.SeedUnregisteredAfter
	downloads.SeedUnregisteredAfter = 2
	t.Cleanup(func() { downloads.SeedUnregisteredAfter = after })
	s := newSeedingHarness(t, map[string]string{"minimumratio": "5", "minimumseedtime": "9999999"}, boolPointer(true),
		func(update *ent.TorrentClientUpdateOne) { update.SetRemoval(torrentclient.RemovalRemoveData) })
	payload, library := s.importAndSeed()
	assertSameFile(t, payload, library)
	if row := s.seedTo(0.1, 60); row.Retention != download.RetentionSeeding {
		t.Fatalf("removed before the obligation: %+v", row)
	}
	s.fake.SetTracker(&qbtest.Tracker{Status: 4, Message: "Unregistered torrent"})
	row := s.waitFor(func(row *ent.Download) bool { return row.Retention == download.RetentionRemoved })
	if row.Removal == nil || *row.Removal != download.RemovalRemove || row.DataDeleted || s.fake.DataDeletes() != 0 || s.fake.Present() {
		t.Fatalf("unregistered removal = %+v", row)
	}
	assertFile(t, payload, true)
	assertFile(t, library, true)
}
