package deluge

import (
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/tracker"
)

func TestTrackerStatus(t *testing.T) {
	// Message shapes of Deluge 2.1.1 core/torrentmanager.py.
	for message, want := range map[string]tracker.Status{
		"":                                    tracker.Unknown,
		"Announce Sent":                       tracker.Unknown,
		"Announce OK":                         tracker.OK,
		"Warning: Dupe.Nuked (url) slow":      tracker.OK,
		"Error: unregistered torrent":         tracker.Unregistered,
		"Error: Torrent not found":            tracker.Unregistered,
		"Error: timed out":                    tracker.Down,
		"Error: something else":               tracker.Down,
		"Error: ":                             tracker.Down,
		"some text of another daemon version": tracker.Unknown,
	} {
		if got := trackerStatus(message); got != want {
			t.Errorf("%q = %q, want %q", message, got, want)
		}
	}
}

func TestLifecycleRates(t *testing.T) {
	number := func(v int64) *int64 { return &v }
	message := "Error: unregistered torrent"
	got, err := (&lifecycleRow{State: "Downloading", DownRate: number(2048), UpRate: number(-1), ETA: number(-1),
		SinceTransfer: number(0), TrackerStatus: &message}).status(hash)
	if err != nil || got.DownRate != 2048 || got.UpRate != 0 || got.ETA != -1 || got.SinceTransfer == nil ||
		*got.SinceTransfer != 0 || got.Tracker != tracker.Unregistered {
		t.Fatalf("status: %+v %v", got, err)
	}
	got, err = (&lifecycleRow{State: "Downloading", SinceTransfer: number(-1)}).status(hash)
	if err != nil || got.SinceTransfer != nil || got.Tracker != "" || got.ETA != 0 {
		t.Fatalf("status: %+v %v", got, err)
	}
}

const filesParams = `["` + hash + `",["files","file_priorities"]]`

func filesStep(result string) step {
	return step{method: "core.get_torrent_status", params: filesParams, result: result}
}

func TestSkipFiles(t *testing.T) {
	two := `{"files":[{"index":0,"path":"a/movie.mkv","size":10,"offset":0},{"index":1,"path":"a/x.exe","size":1,"offset":10}],"file_priorities":[7,4]}`
	set := step{method: "core.set_torrent_options", params: `[["` + hash + `"],{"file_priorities":[7,0]}]`, result: "null"}
	s := session(t, filesStep(two), set)
	if err := s.SkipFiles(t.Context(), hash, []int{1}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, result string
		indexes      []int
		want         error
	}{
		{"absent", `{}`, []int{0}, ErrNotFound},
		{"metadata pending", `{"files":[],"file_priorities":[]}`, []int{0}, ErrConfig},
		{"out of range", two, []int{2}, ErrConfig},
		{"short priorities", `{"files":[{"index":0,"path":"a","size":1}],"file_priorities":[]}`, []int{0}, ErrResponse},
		{"bad index", `{"files":[{"index":1,"path":"a","size":1}]}`, []int{0}, ErrResponse},
	} {
		s := session(t, filesStep(tc.result))
		if err := s.SkipFiles(t.Context(), hash, tc.indexes); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestPauseResume(t *testing.T) {
	ids := `[["` + hash + `"]]`
	s := session(t, step{method: "core.pause_torrent", params: ids, result: "null"},
		step{method: "core.resume_torrent", params: ids, result: "null"})
	if err := errors.Join(s.Pause(t.Context(), hash), s.Resume(t.Context(), hash)); err != nil {
		t.Fatal(err)
	}
	if err := session(t).Pause(t.Context(), "*"); !errors.Is(err, ErrConfig) {
		t.Fatal("accepted invalid selection")
	}
}
