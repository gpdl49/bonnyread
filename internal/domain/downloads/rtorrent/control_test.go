package rtorrent_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent/rtorrenttest"
)

const controlHash = "0123456789abcdef0123456789abcdef01234567"

func controlClient(t *testing.T) (*rtorrenttest.Server, *rtorrent.Client) {
	t.Helper()
	fake := rtorrenttest.New("/data")
	t.Cleanup(fake.Close)
	client, err := rtorrent.New(fake.Endpoint(), rtorrenttest.Username, rtorrenttest.Secret)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return fake, client
}

func TestStopStartAndRates(t *testing.T) {
	fake, client := controlClient(t)
	for name, err := range map[string]error{
		"stop":  client.Stop(t.Context(), controlHash),
		"start": client.Start(t.Context(), controlHash),
		"skip":  client.SkipFiles(t.Context(), controlHash, []int{0}),
	} {
		if !errors.Is(err, rtorrent.ErrNotFound) {
			t.Errorf("%s of a missing torrent = %v", name, err)
		}
	}
	if _, err := client.Files(t.Context(), controlHash); !errors.Is(err, rtorrent.ErrNotFound) {
		t.Errorf("files of a missing torrent = %v", err)
	}
	if err := client.Stop(t.Context(), controlHash+":f0"); err != rtorrent.ErrHash {
		t.Errorf("file target = %v", err)
	}

	fake.Set(controlHash, rtorrenttest.Torrent{"d.down.rate": int64(2048), "d.up.rate": int64(512)})
	status, err := client.Status(t.Context(), controlHash)
	if err != nil || status.DownRate != 2048 || status.UpRate != 512 {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if err := client.Stop(t.Context(), controlHash); err != nil {
		t.Fatal(err)
	}
	if status, err = client.Status(t.Context(), controlHash); err != nil || status.Started {
		t.Fatalf("stopped = %+v, %v", status, err)
	}
	if err := client.Start(t.Context(), controlHash); err != nil {
		t.Fatal(err)
	}
	if status, err = client.Status(t.Context(), controlHash); err != nil || !status.Started {
		t.Fatalf("started = %+v, %v", status, err)
	}
}

func TestFileSelection(t *testing.T) {
	fake, client := controlClient(t)
	fake.Set(controlHash, rtorrenttest.Torrent{"d.is_meta": true})
	if files, err := client.Files(t.Context(), controlHash); err != nil || len(files) != 0 {
		t.Fatalf("magnet = %v, %v", files, err)
	}

	fake.Set(controlHash, rtorrenttest.Torrent{"d.is_meta": false, "d.is_multi_file": true, "d.name": "Release"})
	listed := []rtorrenttest.File{{Path: "movie.mkv", Size: 5 << 30, Priority: 1}, {Path: "Sample/a&b.exe", Size: 7, Priority: 1}}
	fake.SetFiles(controlHash, listed...)
	files, err := client.Files(t.Context(), controlHash)
	want := []rtorrent.File{{Index: 0, Path: "Release/movie.mkv", Size: 5 << 30, Priority: 1},
		{Index: 1, Path: "Release/Sample/a&b.exe", Size: 7, Priority: 1}}
	if err != nil || !slices.Equal(files, want) {
		t.Fatalf("files = %+v, %v", files, err)
	}

	if err := client.SkipFiles(t.Context(), controlHash, []int{-1}); err != rtorrent.ErrConfig {
		t.Fatalf("negative index = %v", err)
	}
	if err := client.SkipFiles(t.Context(), controlHash, []int{1}); err != nil {
		t.Fatal(err)
	}
	if got := fake.Files(controlHash); got[0].Priority != 1 || got[1].Priority != 0 || fake.PriorityUpdates(controlHash) != 1 {
		t.Fatalf("after skip = %+v, %d updates", got, fake.PriorityUpdates(controlHash))
	}
	if err := client.SkipFiles(t.Context(), controlHash, []int{9}); !errors.Is(err, rtorrent.ErrRejected) {
		t.Fatalf("unknown index = %v", err)
	}

	// More indexes than one request holds are applied once, at the end.
	many := make([]rtorrenttest.File, 1201)
	indexes := make([]int, len(many))
	for i := range many {
		many[i], indexes[i] = rtorrenttest.File{Path: "f", Size: 1, Priority: 1}, i
	}
	fake.SetFiles(controlHash, many...)
	before := fake.PriorityUpdates(controlHash)
	if err := client.SkipFiles(t.Context(), controlHash, indexes); err != nil {
		t.Fatal(err)
	}
	if fake.Files(controlHash)[1200].Priority != 0 || fake.PriorityUpdates(controlHash) != before+1 {
		t.Fatal("batched skip not applied once")
	}

	// A single-file torrent's path is the file itself.
	fake.Set(controlHash, rtorrenttest.Torrent{"d.is_multi_file": false})
	fake.SetFiles(controlHash, rtorrenttest.File{Path: "movie.mkv", Size: 1})
	if files, err := client.Files(t.Context(), strings.ToUpper(controlHash)); err != nil || len(files) != 1 || files[0].Path != "movie.mkv" {
		t.Fatalf("single file = %+v, %v", files, err)
	}
	fake.SetFiles(controlHash, rtorrenttest.File{Path: "../escape", Size: 1})
	if _, err := client.Files(t.Context(), controlHash); err != rtorrent.ErrResponse {
		t.Fatalf("unsafe path = %v", err)
	}
}
