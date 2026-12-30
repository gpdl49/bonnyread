package app

import (
	"slices"
	"testing"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/deluge"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/deluge/delugetest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/tracker"
)

func TestDelugeETA(t *testing.T) {
	for name, tc := range map[string]struct {
		state     string
		eta, rate int64
		want      int64
	}{
		"estimated":   {"Downloading", 60, 10, 60},
		"stalled":     {"Downloading", 0, 0, qbittorrent.InfiniteETA},
		"over a year": {"Downloading", -1, 1, qbittorrent.InfiniteETA},
		"paused":      {"Paused", 0, 0, 0},
		"seed ratio":  {"Seeding", 90, 0, 0},
	} {
		if got := delugeETA(deluge.Status{State: tc.state, ETA: tc.eta, DownRate: tc.rate}); got != tc.want {
			t.Errorf("%s = %d, want %d", name, got, tc.want)
		}
	}
}

func TestDelugeCapabilities(t *testing.T) {
	fake := delugetest.New(t.TempDir())
	t.Cleanup(fake.Close)
	fake.Set(managedHash, delugetest.Torrent{
		"name": "movie", "state": "Downloading", "download_location": "/save", "progress": 50.0, "is_finished": false,
		"private": true, "piece_length": 16384, "download_payload_rate": 100, "upload_payload_rate": 5, "eta": 30,
		"time_since_transfer": 60, "tracker_status": "Error: unregistered torrent",
		"files":           []map[string]any{{"index": 0, "path": "movie/movie.mkv", "size": 10}, {"index": 1, "path": "movie/x.exe", "size": 1}},
		"file_priorities": []int{4, 4},
	})
	transport, err := newDelugeDownloader(qbittorrent.Config{URL: fake.URL, Mode: delugeMode, Secret: delugetest.Secret})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(transport.(*delugeDownloader).CloseIdleConnections)
	adapter := dlclient.TorrentAdapter{Transport: transport, Kind: dlclient.Deluge}
	if caps := adapter.Caps(); !caps.Stop || !caps.FileSelection {
		t.Fatalf("caps: %+v", caps)
	}
	ctx := t.Context()
	before := time.Now().Add(-time.Minute).Unix()
	torrents, err := transport.List(ctx, qbittorrent.Category, managedHash)
	if err != nil || len(torrents) != 1 {
		t.Fatalf("list: %v %v", torrents, err)
	}
	got := torrents[0]
	if got.DownRate != 100 || got.UpRate != 5 || got.ETA != 30 || got.Tracker != string(tracker.Unregistered) ||
		got.LastActivity < before || got.LastActivity > time.Now().Unix()-60 {
		t.Fatalf("torrent: %+v", got)
	}
	files, err := adapter.Files(ctx, managedHash)
	want := []dlclient.File{{Index: 0, Path: "movie/movie.mkv", Size: 10}, {Index: 1, Path: "movie/x.exe", Size: 1}}
	if err != nil || !slices.Equal(files, want) {
		t.Fatalf("files: %v %v", files, err)
	}
	if err := adapter.SkipFiles(ctx, managedHash, []int{1}); err != nil {
		t.Fatal(err)
	}
	if priorities, ok := fake.Get(managedHash, "file_priorities").([]any); !ok || !slices.Equal(priorities, []any{4.0, 0.0}) {
		t.Fatalf("priorities: %v", fake.Get(managedHash, "file_priorities"))
	}
	if err := adapter.Stop(ctx, managedHash); err != nil || fake.Get(managedHash, "state") != "Paused" {
		t.Fatalf("stop: %v", err)
	}
	if err := adapter.Start(ctx, managedHash); err != nil || fake.Get(managedHash, "state") != "Downloading" {
		t.Fatalf("start: %v", err)
	}
}
