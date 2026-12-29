package qbittorrent_test

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/tracker"
)

func TestCapabilityOperations(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		ctx := t.Context()
		root := t.TempDir()
		fake := qbtest.New(root, qbittorrent.Bearer)
		defer fake.Close()
		fake.Legacy(legacy)
		client, err := qbittorrent.New(fake.Config())
		if err != nil {
			t.Fatal(err)
		}
		defer client.CloseIdleConnections()
		if err := client.Add(ctx, qbittorrent.AddRequest{URL: "magnet:?xt=urn:btih:" + qbtest.Hash, Category: qbittorrent.Category,
			SavePath: filepath.Join(root, "x")}); err != nil {
			t.Fatal(err)
		}

		// Rates and tracker status on a single-torrent listing only.
		fake.SetRates(2048, 512, 600)
		fake.SetTracker(&qbtest.Tracker{Status: 4, Message: "Unregistered torrent"})
		one, err := client.List(ctx, qbittorrent.Category, qbtest.Hash)
		if err != nil || len(one) != 1 {
			t.Fatalf("list = %v, %v", one, err)
		}
		if got := one[0]; got.DownRate != 2048 || got.UpRate != 512 || got.ETA != 600 || got.Tracker != string(tracker.Unregistered) {
			t.Fatalf("observed = %+v", got)
		}
		all, err := client.List(ctx, qbittorrent.Category, "")
		if err != nil || len(all) != 1 || all[0].Tracker != "" {
			t.Fatalf("category listing = %+v, %v", all, err)
		}
		fake.SetTracker(&qbtest.Tracker{Status: 2})
		if status, err := client.Trackers(ctx, qbtest.Hash); err != nil || status != tracker.OK {
			t.Fatalf("working tracker = %s, %v", status, err)
		}
		fake.SetTracker(nil)
		if status, _ := client.Trackers(ctx, qbtest.Hash); status != tracker.Unknown {
			t.Fatalf("DHT only = %s", status)
		}

		// Stop and start, falling back to pause/resume on 4.x.
		if err := client.Stop(ctx, qbtest.Hash); err != nil {
			t.Fatalf("legacy=%v stop: %v", legacy, err)
		}
		if err := client.Start(ctx, qbtest.Hash); err != nil {
			t.Fatal(err)
		}

		// Tags never touch the category.
		if err := client.AddTags(ctx, qbtest.Hash, []string{"bonnyread:failed", "slow"}); err != nil {
			t.Fatal(err)
		}
		if err := client.RemoveTags(ctx, qbtest.Hash, []string{"slow"}); err != nil {
			t.Fatal(err)
		}
		if err := client.AddTags(ctx, qbtest.Hash, []string{"a,b"}); err == nil {
			t.Fatal("a tag with a comma must be rejected")
		}

		// Files and skipping.
		fake.SetFiles([]qbittorrent.File{{Index: 0, Name: "m/movie.mkv", Size: 100, Priority: 1}, {Index: 1, Name: "m/sample.exe", Size: 5, Priority: 1}})
		files, err := client.Files(ctx, qbtest.Hash)
		if err != nil || len(files) != 2 || files[1].Name != "m/sample.exe" || files[1].Index != 1 {
			t.Fatalf("files = %+v, %v", files, err)
		}
		if err := client.SkipFiles(ctx, qbtest.Hash, []int{1}); err != nil {
			t.Fatal(err)
		}
		stops, starts, tags, skipped := fake.Actions()
		if stops != 1 || starts != 1 || !slices.Equal(tags, []string{"bonnyread:failed"}) || !slices.Equal(skipped, []int{1}) {
			t.Fatalf("actions = %d %d %v %v", stops, starts, tags, skipped)
		}
	}
}
