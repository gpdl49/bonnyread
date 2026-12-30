package housekeeping

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
)

type orphanFixture struct {
	t    *testing.T
	root string
	o    OrphanOptions
}

func newOrphanFixture(t *testing.T) *orphanFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &orphanFixture{t: t, root: filepath.Join(base, "downloads")}
	f.o = OrphanOptions{Roots: []string{f.root}, Libraries: []string{filepath.Join(base, "library")},
		Excludes: DefaultExcludes(), QuarantineDir: filepath.Join(base, "quarantine"), Now: time.Now()}
	return f
}

// file writes data at root/name, last modified age ago along with its
// directories below the root.
func (f *orphanFixture) file(name, data string, age time.Duration) string {
	f.t.Helper()
	path := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		f.t.Fatal(err)
	}
	for p := path; p != f.root; p = filepath.Dir(p) {
		if err := os.Chtimes(p, f.o.Now.Add(-age), f.o.Now.Add(-age)); err != nil {
			f.t.Fatal(err)
		}
	}
	return path
}

func (f *orphanFixture) run() Report {
	f.t.Helper()
	report, err := CleanOrphans(context.Background(), f.o)
	if err != nil {
		f.t.Fatal(err)
	}
	return report
}

func (f *orphanFixture) quarantined(name string) []string {
	f.t.Helper()
	found, err := filepath.Glob(filepath.Join(f.o.QuarantineDir, "orphan-*", name))
	if err != nil {
		f.t.Fatal(err)
	}
	return found
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

const old = 48 * time.Hour

func TestOrphansAreQuarantinedUnlessClaimedYoungExcludedOrLinked(t *testing.T) {
	f := newOrphanFixture(t)
	orphan := f.file("orphan/video.mkv", "12345", old)
	young := f.file("young/video.mkv", "x", time.Hour)
	// An old directory with a newly written file is still in use.
	busy := f.file("busy/part", "x", time.Hour)
	if err := os.Chtimes(filepath.Dir(busy), f.o.Now.Add(-old), f.o.Now.Add(-old)); err != nil {
		t.Fatal(err)
	}
	inside := f.file("claimed-inside/video.mkv", "x", old)
	outer := f.file("claimed-outer/video.mkv", "x", old)
	hidden := f.file(".hidden/video.mkv", "x", old)
	custom := f.file("keep-me/video.mkv", "x", old)
	target := f.file("young/target", "x", time.Hour)
	link := filepath.Join(f.root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	f.o.Excludes = append(f.o.Excludes, "keep-*")
	f.o.Claimed = []string{inside, filepath.Dir(outer), ""}

	report := f.run()
	if report.Quarantined != 1 || report.QuarantinedBytes != 5 || report.Purged != 0 {
		t.Fatalf("report = %+v", report)
	}
	if exists(filepath.Dir(orphan)) || len(f.quarantined("orphan/video.mkv")) != 1 {
		t.Fatal("the orphan was not quarantined")
	}
	for _, path := range []string{young, busy, inside, outer, hidden, custom, link} {
		if !exists(path) {
			t.Errorf("%s was moved", path)
		}
	}
}

func TestOrphanCollisionsPurgeAndForeignQuarantineEntries(t *testing.T) {
	f := newOrphanFixture(t)
	f.file("same", "first", old)
	f.run()
	f.file("same", "second", old)
	f.run()
	if got := f.quarantined("same"); len(got) != 2 {
		t.Fatalf("quarantined = %v", got)
	}
	foreign := filepath.Join(f.o.QuarantineDir, "operator-notes")
	if err := os.MkdirAll(foreign, 0o750); err != nil {
		t.Fatal(err)
	}
	// The entry's own age does not count, only its time in quarantine.
	f.o.Now = f.o.Now.Add(DefaultPurgeAfter - time.Hour)
	if report := f.run(); report.Purged != 0 {
		t.Fatalf("purged early: %+v", report)
	}
	f.o.Now = f.o.Now.Add(2 * time.Hour)
	report := f.run()
	if report.Purged != 2 || report.PurgedBytes != int64(len("first")+len("second")) {
		t.Fatalf("report = %+v", report)
	}
	if len(f.quarantined("same")) != 0 || !exists(foreign) {
		t.Fatal("purge removed the wrong entries")
	}
}

func TestOrphanMoveAcrossDevicesCopiesThenDeletes(t *testing.T) {
	f := newOrphanFixture(t)
	path := f.file("show/season/episode.mkv", "payload", old)
	if err := os.Symlink("episode.mkv", filepath.Join(filepath.Dir(path), "alias")); err != nil {
		t.Fatal(err)
	}
	for p := filepath.Dir(path); p != f.root; p = filepath.Dir(p) {
		if err := os.Chtimes(p, f.o.Now.Add(-old), f.o.Now.Add(-old)); err != nil {
			t.Fatal(err)
		}
	}
	// The link's own time is new, so judge the run a day later.
	f.o.Now = f.o.Now.Add(old)
	rename = func(from, to string) error {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: syscall.EXDEV}
	}
	t.Cleanup(func() { rename = os.Rename })
	f.run()
	copied := f.quarantined("show/season/episode.mkv")
	if len(copied) != 1 || exists(filepath.Join(f.root, "show")) {
		t.Fatalf("copied = %v", copied)
	}
	if data, err := os.ReadFile(copied[0]); err != nil || string(data) != "payload" {
		t.Fatalf("copy = %q, %v", data, err)
	}
	if link, err := os.Readlink(filepath.Join(filepath.Dir(copied[0]), "alias")); err != nil || link != "episode.mkv" {
		t.Fatalf("link = %q, %v", link, err)
	}
}

func TestOrphanRunRefusesLibraryAndQuarantineOverlap(t *testing.T) {
	cases := map[string]func(f *orphanFixture, orphan string){
		"root inside library":     func(f *orphanFixture, _ string) { f.o.Libraries = []string{filepath.Dir(f.root)} },
		"library inside root":     func(f *orphanFixture, orphan string) { f.o.Libraries = []string{filepath.Dir(orphan)} },
		"quarantine in library":   func(f *orphanFixture, _ string) { f.o.Libraries = []string{f.o.QuarantineDir} },
		"quarantine in scan root": func(f *orphanFixture, _ string) { f.o.QuarantineDir = filepath.Join(f.root, "q") },
		"root symlinked into library": func(f *orphanFixture, _ string) {
			link := filepath.Join(filepath.Dir(f.root), "alias")
			if err := os.Symlink(f.root, link); err != nil {
				f.t.Fatal(err)
			}
			f.o.Libraries, f.o.Roots = []string{f.root}, []string{link}
		},
	}
	for name, configure := range cases {
		t.Run(name, func(t *testing.T) {
			f := newOrphanFixture(t)
			orphan := f.file("orphan/video.mkv", "x", old)
			configure(f, orphan)
			if _, err := CleanOrphans(context.Background(), f.o); err == nil {
				t.Fatal("the run was not refused")
			}
			if !exists(orphan) {
				t.Fatal("the run moved a file")
			}
		})
	}
}

func TestClientPathsRequireCompleteListings(t *testing.T) {
	complete := dlclient.Snapshot{OK: true, Complete: true, Items: []dlclient.Observation{{OutputPath: "/d/a"}, {}}}
	paths, err := ClientPaths(complete)
	if err != nil || len(paths) != 1 || paths[0] != "/d/a" {
		t.Fatalf("paths = %v, %v", paths, err)
	}
	for _, other := range []dlclient.Snapshot{{OK: true}, {Complete: true}} {
		if _, err := ClientPaths(complete, other); !errors.Is(err, ErrIncomplete) {
			t.Fatalf("err = %v", err)
		}
	}
}

func TestCleanStagingDeletesFinishedAndUnknownDownloads(t *testing.T) {
	f := newOrphanFixture(t)
	const running, finished, fresh = "01920000-0000-7000-8000-000000000001", "01920000-0000-7000-8000-000000000002", "01920000-0000-7000-8000-000000000003"
	f.file(running+"/a", "x", 2*time.Hour)
	f.file(finished+"/a", "x", 2*time.Hour)
	f.file(running+".partial/a", "x", 2*time.Hour)
	f.file(finished+".partial/a", "x", 2*time.Hour)
	f.file(fresh+"/a", "x", time.Minute)
	f.file("not-a-download/a", "x", 2*time.Hour)
	deleted, err := CleanStaging(context.Background(), f.root, f.o.Libraries,
		func(_ context.Context, id string) (bool, error) { return id == running, nil }, f.o.Now)
	if err != nil || deleted != 2 {
		t.Fatalf("deleted = %d, %v", deleted, err)
	}
	for name, want := range map[string]bool{running: true, finished: false, fresh: true, running + ".partial": true, finished + ".partial": false, "not-a-download": true} {
		if exists(filepath.Join(f.root, name)) != want {
			t.Errorf("%s exists = %v", name, !want)
		}
	}
	if _, err := CleanStaging(context.Background(), f.root, []string{f.root}, nil, f.o.Now); !errors.Is(err, ErrLibraryOverlap) {
		t.Fatalf("overlap err = %v", err)
	}
}

func TestCleanStagingKeepsLibraryFileAfterHardlinkOrCopy(t *testing.T) {
	for _, name := range []string{"hardlink", "copy"} {
		t.Run(name, func(t *testing.T) {
			f := newOrphanFixture(t)
			const id = "01920000-0000-7000-8000-000000000004"
			const payload = "staged media"
			source := f.file(id+"/video.mkv", payload, 0)
			library := f.o.Libraries[0]
			if err := os.MkdirAll(library, 0o750); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(library, "video.mkv")
			var err error
			if name == "hardlink" {
				err = os.Link(source, target)
			} else {
				err = os.WriteFile(target, []byte(payload), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			inactive := func(context.Context, string) (bool, error) { return false, nil }
			if deleted, err := CleanStaging(t.Context(), f.root, f.o.Libraries, inactive, f.o.Now.Add(30*time.Minute)); err != nil || deleted != 0 {
				t.Fatalf("recent staging: deleted %d, %v", deleted, err)
			}
			if deleted, err := CleanStaging(t.Context(), f.root, f.o.Libraries, inactive, f.o.Now.Add(2*time.Hour)); err != nil || deleted != 1 {
				t.Fatalf("expired staging: deleted %d, %v", deleted, err)
			}
			if exists(filepath.Dir(source)) {
				t.Fatal("expired staging directory remained")
			}
			if data, err := os.ReadFile(target); err != nil || string(data) != payload {
				t.Fatalf("library file changed: %q, %v", data, err)
			}
		})
	}
}

func TestIdentifiedQuarantineRecoversFromInterruptedRename(t *testing.T) {
	for _, afterRename := range []bool{false, true} {
		name := "before rename"
		if afterRename {
			name = "after rename"
		}
		t.Run(name, func(t *testing.T) {
			f := newOrphanFixture(t)
			source := f.file("released/video.mkv", "payload", old)
			f.o.Now = f.o.Now.Add(old)
			f.o.Identify = func(context.Context, string) (Candidate, error) {
				return Candidate{Identified: true, Check: func(context.Context) (bool, error) { return true, nil }}, nil
			}
			crash := errors.New("simulated process stop")
			renameIdentified = func(root *os.Root, from, to string) error {
				if afterRename {
					if err := root.Rename(from, to); err != nil {
						return err
					}
				}
				panic(crash)
			}
			func() {
				defer func() {
					renameIdentified = (*os.Root).Rename
					if got := recover(); got != crash {
						t.Fatalf("expected interrupted rename, got %v", got)
					}
				}()
				f.run()
			}()
			initial := f.quarantined("released/video.mkv")
			if exists(source) == afterRename || (len(initial) == 1) != afterRename {
				t.Fatal("interruption lost or duplicated the source")
			}
			f.run()
			if exists(source) || len(f.quarantined("released/video.mkv")) != 1 {
				t.Fatal("cleanup did not recover from interrupted quarantine")
			}
		})
	}
}
