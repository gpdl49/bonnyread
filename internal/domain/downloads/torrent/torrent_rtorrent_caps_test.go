package torrent

import (
	"slices"
	"testing"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent/rtorrenttest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/tracker"
)

// Messages as rTorrent 0.9.8 writes them to d.message (DLD-005).
func TestRTorrentTrackerMessages(t *testing.T) {
	for message, want := range map[string]tracker.Status{
		"": "",
		`Tracker: [Failure reason "Unregistered torrent"]`:                             tracker.Unregistered,
		`Tracker: [Failure reason "Torrent not registered"]`:                           tracker.Unregistered,
		`Tracker: [Failure reason "torrent has been deleted"]`:                         tracker.Unregistered,
		"Tracker: [Timeout was reached]":                                               tracker.Down,
		"Tracker: [Couldn't resolve host name]":                                        tracker.Down,
		"Tracker: [Couldn't connect to server]":                                        tracker.Down,
		"Low diskspace.":                                                               "",
		"Download registered as completed, but hash check returned unfinished chunks.": "",
	} {
		if got := RTorrentTracker(message); got != string(want) {
			t.Errorf("%q = %q, want %q", message, got, want)
		}
	}
}

func TestRTorrentRatesAndETA(t *testing.T) {
	base := rtorrent.Status{Hash: managedHash, SavePath: "/save", Name: "movie.mkv", Started: true, Active: true, SizeBytes: 100, LeftBytes: 95, CompletedBytes: 5}
	for name, tc := range map[string]struct {
		change func(*rtorrent.Status)
		eta    int64
	}{
		"moving":   {func(s *rtorrent.Status) { s.DownRate = 10 }, 10},
		"stalled":  {func(*rtorrent.Status) {}, qbittorrent.InfiniteETA},
		"capped":   {func(s *rtorrent.Status) { s.LeftBytes, s.DownRate = 1<<50, 1 }, qbittorrent.InfiniteETA},
		"stopped":  {func(s *rtorrent.Status) { s.Started = false }, 0},
		"magnet":   {func(s *rtorrent.Status) { s.Meta, s.Name = true, "" }, 0},
		"complete": {func(s *rtorrent.Status) { s.Complete, s.LeftBytes, s.CompletedBytes = true, 0, 100 }, 0},
	} {
		status := base
		tc.change(&status)
		got := RTorrentSnapshot(status, qbittorrent.Category, time.Now())
		if got.ETA != tc.eta || got.DownRate != status.DownRate || got.LastActivity != 0 {
			t.Errorf("%s: ETA %d, rate %d", name, got.ETA, got.DownRate)
		}
	}
}

func TestRTorrentStopAndFileSelection(t *testing.T) {
	root := t.TempDir()
	fake := rtorrenttest.New(root)
	t.Cleanup(fake.Close)
	fake.Set(managedHash, rtorrenttest.Torrent{"d.is_multi_file": true, "d.name": "Release"})
	fake.SetFiles(managedHash, rtorrenttest.File{Path: "movie.mkv", Size: 9, Priority: 1})
	downloader, err := NewRTorrentDownloader(qbittorrent.Config{URL: fake.Endpoint(), Mode: RTorrentMode, User: rtorrenttest.Username, Secret: rtorrenttest.Secret}, root)
	if err != nil {
		t.Fatal(err)
	}
	adapter := dlclient.TorrentAdapter{Transport: downloader, Kind: dlclient.RTorrent, Root: root, Category: qbittorrent.Category}
	if caps := adapter.Caps(); !caps.Stop || !caps.FileSelection || caps.Labels != dlclient.LabelDirectory {
		t.Fatalf("caps = %+v", caps)
	}
	if err := adapter.Stop(t.Context(), managedHash); err != nil || fake.Get(managedHash, "d.state") != false {
		t.Fatalf("stop = %v", err)
	}
	if err := adapter.Start(t.Context(), managedHash); err != nil || fake.Get(managedHash, "d.state") != true {
		t.Fatalf("start = %v", err)
	}
	files, err := adapter.Files(t.Context(), managedHash)
	if err != nil || !slices.Equal(files, []dlclient.File{{Index: 0, Path: "Release/movie.mkv", Size: 9}}) {
		t.Fatalf("files = %+v, %v", files, err)
	}
	if err := adapter.SkipFiles(t.Context(), managedHash, []int{0}); err != nil || fake.Files(managedHash)[0].Priority != 0 {
		t.Fatalf("skip = %v", err)
	}
}
