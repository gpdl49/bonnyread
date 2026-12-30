//go:build darwin || linux

package blackhole

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func tempRoot(t *testing.T) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestPublishReplayAfterConsumption(t *testing.T) {
	root, id := tempRoot(t), uuid.New()
	data := []byte("d4:info\x00\xffe")
	ref, err := Publish(root, id, bytes.NewReader(data))
	must(t, err)
	if ref != id.String()+".torrent" {
		t.Fatal(ref)
	}
	got, err := root.ReadFile(ref)
	must(t, err)
	if !bytes.Equal(got, data) {
		t.Fatalf("published %x", got)
	}
	must(t, root.Remove(ref)) // simulate the watcher consuming its input
	for _, tc := range []struct {
		payload  []byte
		conflict bool
	}{{data, false}, {[]byte("different"), true}} {
		got, err := Publish(root, id, bytes.NewReader(tc.payload))
		if tc.conflict {
			if !errors.Is(err, ErrIndeterminate) {
				t.Fatal(err)
			}
		} else if err != nil || got != ref {
			t.Fatal(got, err)
		}
		if _, err := root.Lstat(ref); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("resubmitted", err)
		}
	}
}

func TestPublishRejectsConflictsAndIncompleteClaim(t *testing.T) {
	for _, kind := range []string{"existing", "symlink", "claim"} {
		t.Run(kind, func(t *testing.T) {
			root, id := tempRoot(t), uuid.New()
			ref := id.String() + ".torrent"
			switch kind {
			case "existing":
				must(t, root.WriteFile(ref, []byte("keep"), 0600))
			case "symlink":
				must(t, root.WriteFile("owned", []byte("keep"), 0600))
				must(t, root.Symlink("owned", ref))
			case "claim":
				must(t, root.Mkdir(".bonnyread-"+id.String(), 0700))
			}
			_, err := Publish(root, id, bytes.NewBufferString("new"))
			if err == nil {
				t.Fatal("accepted conflict")
			}
			got, err := root.ReadFile(ref)
			if kind == "claim" {
				if !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
			} else if err != nil || string(got) != "keep" {
				t.Fatal(got, err)
			}
		})
	}
}

func TestPublishBoundAndConcurrentClaim(t *testing.T) {
	root, id := tempRoot(t), uuid.New()
	for _, size := range []int{0, MaxTorrentBytes + 1} {
		if _, err := Publish(root, id, bytes.NewReader(make([]byte, size))); err == nil {
			t.Fatal(size)
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			_, err := Publish(root, id, bytes.NewBufferString("original"))
			if err != nil && !errors.Is(err, ErrIndeterminate) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	got, err := root.ReadFile(id.String() + ".torrent")
	if err != nil || string(got) != "original" {
		t.Fatal(got, err)
	}
}

func TestObserveStableDirectory(t *testing.T) {
	root, id := tempRoot(t), uuid.New()
	name := id.String()
	must(t, root.Mkdir(name, 0700))
	must(t, root.Mkdir(name+"/season", 0700))
	must(t, root.WriteFile(name+"/season/a", []byte("abc"), 0600))
	must(t, root.WriteFile(name+"/b", []byte("def"), 0600))
	now := time.Now()
	var state Observation
	poll := func(offset time.Duration, ready bool) {
		t.Helper()
		var err error
		state, err = Observe(root, id, now.Add(offset), 0, state)
		must(t, err)
		if state.Entry != name || state.Bytes != 6 || state.Ready != ready {
			t.Fatal(offset, state)
		}
	}
	poll(0, false)
	poll(DefaultSettle-1, false)
	poll(DefaultSettle, true)
	must(t, root.Rename(name+"/b", name+"/c")) // same total
	poll(DefaultSettle+1, false)
	poll(2*DefaultSettle+1, true)
	state, err := Observe(root, id, now.Add(DefaultSettle), 0, state)
	must(t, err)
	if state.Ready || state.Entry != "" {
		t.Fatal("accepted a sample behind the clock high-water mark")
	}
}

func TestObserveExactUnambiguousAndConfined(t *testing.T) {
	root, id := tempRoot(t), uuid.New()
	name := id.String()
	now := time.Now()
	previous := Observation{}
	poll := func(seconds int, want string, ready, bad bool) {
		t.Helper()
		var err error
		previous, err = Observe(root, id, now.Add(time.Duration(seconds)*time.Second), 2*time.Second, previous)
		if (err != nil) != bad || previous.Entry != want || previous.Ready != ready {
			t.Fatal(seconds, previous, err)
		}
	}
	must(t, root.WriteFile(name+"-other.mkv", []byte("x"), 0600))
	poll(0, "", false, false)
	must(t, root.WriteFile(name+".mkv", []byte("x"), 0600))
	poll(1, name+".mkv", false, false)
	poll(3, name+".mkv", true, false)
	must(t, root.WriteFile(name+".mp4", []byte("x"), 0600))
	poll(4, "", false, true)
	must(t, root.Remove(name+".mp4"))
	poll(5, name+".mkv", false, false)
	must(t, root.Remove(name+".mkv"))
	poll(6, "", false, false)
	must(t, root.Mkdir(name, 0700))
	must(t, root.Symlink(t.TempDir(), name+"/escape"))
	poll(7, "", false, true)
	must(t, root.Remove(name+"/escape"))
	poll(8, name, false, false)
	poll(11, name, false, false) // empty directory
}

func TestUnacknowledgedPublicationNeverReplays(t *testing.T) {
	root, id := tempRoot(t), uuid.New()
	ref := id.String() + ".torrent"
	// Model the two disk states after link but before receipt sync.
	must(t, root.Mkdir(".bonnyread-"+id.String(), 0700))
	must(t, root.WriteFile(ref, []byte("same"), 0600))
	for _, consumed := range []bool{false, true} {
		if consumed {
			must(t, root.Remove(ref))
		}
		_, err := Publish(root, id, bytes.NewBufferString("same"))
		if !errors.Is(err, ErrIndeterminate) {
			t.Fatal(err)
		}
		_, err = root.Lstat(ref)
		if consumed && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("recreated consumed torrent", err)
		}
		if !consumed {
			must(t, err)
		}
	}
}

func TestObserveFileGrowthAndReplacement(t *testing.T) {
	root, id := tempRoot(t), uuid.New()
	name := id.String() + ".mkv"
	now := time.Now()
	var state Observation
	poll := func(seconds int, size int64, ready bool) {
		t.Helper()
		var err error
		state, err = Observe(root, id, now.Add(time.Duration(seconds)*time.Second), time.Second, state)
		must(t, err)
		if state.Ready != ready || state.Bytes != size {
			t.Fatal(state)
		}
	}
	must(t, root.WriteFile(name, []byte("ab"), 0600))
	poll(0, 2, false)
	must(t, root.WriteFile(name, []byte("abc"), 0600))
	poll(2, 3, false)
	poll(3, 3, true)
	info, err := root.Stat(name)
	must(t, err)
	must(t, root.WriteFile("replacement", []byte("xyz"), 0600))
	must(t, root.Chtimes("replacement", info.ModTime(), info.ModTime()))
	must(t, root.Rename("replacement", name))
	poll(4, 3, false)
	poll(5, 3, true)
}

func TestPublishKeepsDestinationEntryOnConflict(t *testing.T) {
	for _, kind := range []string{"matching file", "directory", "dangling symlink"} {
		t.Run(kind, func(t *testing.T) {
			root, id := tempRoot(t), uuid.New()
			name := id.String() + ".torrent"
			switch kind {
			case "matching file":
				must(t, root.WriteFile(name, []byte("payload"), 0600))
			case "directory":
				must(t, root.Mkdir(name, 0700))
			case "dangling symlink":
				must(t, root.Symlink("missing", name))
			}
			before, err := root.Lstat(name)
			must(t, err)
			if ref, err := Publish(root, id, bytes.NewBufferString("payload")); ref != "" ||
				!errors.Is(err, fs.ErrExist) || !errors.Is(err, ErrIndeterminate) {
				t.Fatal(ref, err)
			}
			after, err := root.Lstat(name)
			must(t, err)
			if !sameNode(before, after) {
				t.Fatal("publication changed the existing entry")
			}
			// Losing the conflicting entry cannot make the reservation reusable.
			must(t, root.Remove(name))
			if _, err := Publish(root, id, bytes.NewBufferString("payload")); !errors.Is(err, ErrIndeterminate) {
				t.Fatal(err)
			}
			if _, err := root.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
		})
	}
}

func TestObserveSameSizeRewriteWithRestoredMtime(t *testing.T) {
	root, id := tempRoot(t), uuid.New()
	name := id.String() + ".mkv"
	must(t, root.WriteFile(name, []byte("first"), 0600))
	start := time.Unix(1000, 0)
	mtime := start.Add(-time.Hour)
	must(t, root.Chtimes(name, mtime, mtime))
	state, err := Observe(root, id, start, time.Minute, Observation{})
	must(t, err)
	must(t, root.WriteFile(name, []byte("other"), 0600))
	must(t, root.Chtimes(name, mtime, mtime))

	state, err = Observe(root, id, start.Add(time.Minute), time.Minute, state)
	must(t, err)
	if state.Ready || !state.StableSince.Equal(start.Add(time.Minute)) {
		t.Fatal(state)
	}
	state, err = Observe(root, id, start.Add(2*time.Minute), time.Minute, state)
	must(t, err)
	if !state.Ready {
		t.Fatal(state)
	}
}

func TestPublishMagnetFile(t *testing.T) {
	root, id := tempRoot(t), uuid.New()
	uri := []byte("magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567")
	ref, err := publishBytes(root, id, uri, Magnet)
	must(t, err)
	if ref != id.String()+".magnet" {
		t.Fatal(ref)
	}
	got, err := root.ReadFile(ref)
	must(t, err)
	if !bytes.Equal(got, uri) {
		t.Fatalf("published %q", got)
	}
	if _, err := root.Stat(id.String() + ".torrent"); err == nil {
		t.Fatal("a magnet also published a torrent")
	}
	// A replay of the same bytes confirms the receipt.
	if again, err := publishBytes(root, id, uri, Magnet); err != nil || again != ref {
		t.Fatalf("replay = %q, %v", again, err)
	}
	if _, err := publishBytes(root, uuid.New(), uri, Kind(".nzb")); err == nil {
		t.Fatal("published an unsupported kind")
	}
}

func TestBlackholeClassification(t *testing.T) {
	for _, tt := range []struct {
		name                 string
		entries              []string
		closed               bool
		wantEntry, wantError bool
	}{
		{name: "unavailable completed root", closed: true, wantError: true},
		{name: "missing item"},
		{name: "ambiguous item", entries: []string{".mkv", ".rar"}, wantError: true},
		{name: "archive type does not report password status", entries: []string{".rar"}, wantEntry: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root, id := tempRoot(t), uuid.New()
			for _, suffix := range tt.entries {
				must(t, root.WriteFile(id.String()+suffix, []byte("fixture"), 0600))
			}
			if tt.closed {
				must(t, root.Close())
			}
			observation, err := Observe(root, id, time.Now(), time.Second, Observation{})
			if (err != nil) != tt.wantError || (observation.Entry != "") != tt.wantEntry || observation.Ready {
				t.Fatalf("observation = %+v, %v", observation, err)
			}
		})
	}
}
