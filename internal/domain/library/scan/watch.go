package libraryscan

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
)

// Watcher defaults. The suppression window is IMP-082's default.
const (
	DefaultDebounce    = 2 * time.Second
	DefaultMaxDelay    = 30 * time.Second
	DefaultSuppressFor = 30 * time.Second
)

// Watcher turns filesystem events under one root into debounced targeted
// scans of the affected container folders (IMP-082). It never reads file
// contents and is not required for correctness: periodic scans remain
// authoritative and inotify misses changes made on NFS or SMB servers.
type Watcher struct {
	// Root is the root folder's absolute, canonical path.
	Root string
	// Debounce is the quiet period after the last event before scans are
	// scheduled; MaxDelay bounds the wait under a steady event stream.
	Debounce, MaxDelay time.Duration
	// Schedule receives the root-relative container folders to scan. "."
	// means a file directly in the root changed.
	Schedule func(ctx context.Context, folders []string)
	// Suppressed reports paths the import executor touched recently.
	Suppressed func(rel string) bool
	Logger     *slog.Logger
}

// Container is the folder a targeted scan of rel covers: the first path
// component under the root, or "." for a media or sidecar file directly in
// the root.
func Container(rel string) string {
	rel = cleanScope(rel)
	first, _, nested := strings.Cut(rel, "/")
	if !nested && Classify(first) != ClassOther {
		return "."
	}
	return first
}

// Run watches the root until ctx ends or the watch fails.
func (w *Watcher) Run(ctx context.Context) error {
	notify, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	defer notify.Close()
	if err := w.addTree(notify, w.Root); err != nil {
		return err
	}
	debounce, maxDelay := w.Debounce, w.MaxDelay
	if debounce <= 0 {
		debounce = DefaultDebounce
	}
	if maxDelay < debounce {
		maxDelay = max(DefaultMaxDelay, debounce)
	}
	pending := map[string]bool{}
	var first time.Time
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	flush := func() {
		if len(pending) == 0 {
			return
		}
		folders := make([]string, 0, len(pending))
		for folder := range pending {
			folders = append(folders, folder)
		}
		slices.Sort(folders)
		clear(pending)
		w.Schedule(ctx, folders)
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err, ok := <-notify.Errors:
			if !ok {
				return errors.New("watcher closed")
			}
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				// Events were lost: scan the whole root.
				pending["."] = true
				first = time.Now()
				timer.Reset(debounce)
				continue
			}
			w.log().Warn("Library watcher error", "root", w.Root, "error", err)
		case event, ok := <-notify.Events:
			if !ok {
				return errors.New("watcher closed")
			}
			rel, err := filepath.Rel(w.Root, event.Name)
			if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
				continue
			}
			rel = filepath.ToSlash(rel)
			if event.Has(fsnotify.Create) {
				if info, err := os.Lstat(event.Name); err == nil && info.IsDir() {
					_ = w.addTree(notify, event.Name)
				}
			}
			if w.ignored(rel) {
				continue
			}
			if len(pending) == 0 {
				first = time.Now()
			}
			pending[Container(rel)] = true
			wait := min(debounce, max(0, maxDelay-time.Since(first)))
			timer.Reset(wait)
		case <-timer.C:
			flush()
		}
	}
}

func (w *Watcher) ignored(rel string) bool {
	for _, part := range strings.Split(rel, "/") {
		if skippedDirectory(part) {
			return true
		}
	}
	return w.Suppressed != nil && w.Suppressed(rel)
}

// addTree watches dir and every directory below it, skipping the folders a
// walk skips. Symbolic links are not followed.
func (w *Watcher) addTree(notify *fsnotify.Watcher, dir string) error {
	return filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			if name == dir {
				return err
			}
			return fs.SkipDir
		}
		if !entry.IsDir() {
			return nil
		}
		if name != w.Root && skippedDirectory(entry.Name()) {
			return fs.SkipDir
		}
		if err := notify.Add(name); err != nil {
			if name == w.Root {
				return err
			}
			w.log().Warn("Library watcher could not watch a folder", "root", w.Root, "error", err)
		}
		return nil
	})
}

func (w *Watcher) log() *slog.Logger {
	if w.Logger != nil {
		return w.Logger
	}
	return slog.Default()
}

// Suppressor remembers paths the import executor touched so the watcher
// ignores the events they cause (IMP-082). Paths are keyed by root ID and
// root-relative path.
type Suppressor struct {
	For time.Duration
	Now func() time.Time

	mu    sync.Mutex
	until map[string]time.Time
	exact map[string]time.Time // folder entries only, not their contents
}

func (s *Suppressor) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Touch suppresses events for rel (and paths below it) for the window.
func (s *Suppressor) Touch(rootID, rel string) {
	window := s.For
	if window <= 0 {
		window = DefaultSuppressFor
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.until == nil {
		s.until = map[string]time.Time{}
	}
	now := s.now()
	for key, until := range s.until {
		if now.After(until) {
			delete(s.until, key)
		}
	}
	s.until[rootID+"\x00"+cleanScope(rel)] = now.Add(window)
}

// TouchWrite suppresses the events an import causes when it writes the
// root-relative file rel: the file itself and the folders on the way to it,
// which the write may create. Only those exact folder entries are
// suppressed, not the rest of their contents, so an operator's own change in
// the same folder still queues a scan. Journal staging files start with a
// dot and are never watched.
func (s *Suppressor) TouchWrite(rootID, rel string) {
	rel = cleanScope(rel)
	s.Touch(rootID, rel)
	folder := filepathDir(rel)
	window := s.For
	if window <= 0 {
		window = DefaultSuppressFor
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.exact == nil {
		s.exact = map[string]time.Time{}
	}
	now := s.now()
	for key, until := range s.exact {
		if now.After(until) {
			delete(s.exact, key)
		}
	}
	for name := folder; name != "."; name = filepathDir(name) {
		s.exact[rootID+"\x00"+name] = now.Add(window)
	}
}

// Suppressed reports whether rel or one of its parents was touched within
// the window, or rel is a folder an import write passed through.
func (s *Suppressor) Suppressed(rootID, rel string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if until, ok := s.exact[rootID+"\x00"+cleanScope(rel)]; ok && !now.After(until) {
		return true
	}
	for name := cleanScope(rel); ; name = filepathDir(name) {
		if until, ok := s.until[rootID+"\x00"+name]; ok && !now.After(until) {
			return true
		}
		if name == "." {
			return false
		}
	}
}

func filepathDir(name string) string {
	if i := strings.LastIndex(name, "/"); i >= 0 {
		return name[:i]
	}
	return "."
}
