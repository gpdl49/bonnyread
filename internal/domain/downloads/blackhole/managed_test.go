//go:build darwin || linux

package blackhole

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

type insertFunc func(Record) error

func (f insertFunc) InsertIntent(_ context.Context, r Record) error { return f(r) }

// Round-trip exactly what an independent store would need to retain.
func reload(t *testing.T, r Record) Record {
	t.Helper()
	data, err := json.Marshal(r)
	must(t, err)
	var next Record
	must(t, json.Unmarshal(data, &next))
	return next
}

func TestManagedSubmissionOrderAndRecovery(t *testing.T) {
	roots := Roots{tempRoot(t), tempRoot(t)}
	id := uuid.New()
	var stored Record
	payload := []byte("original")
	insert := insertFunc(func(r Record) error {
		if stored.ID != uuid.Nil {
			return fs.ErrExist
		}
		if _, err := roots.Watch.Lstat(".bonnyread-" + id.String()); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("claim before commit", err)
		}
		stored = reload(t, r)
		payload[0] = 'X' // intent and publication must use the same captured bytes
		return nil
	})
	got, err := Submit(t.Context(), insert, roots, id, payload, 0)
	must(t, err)
	if stored.Phase != Intent || got.Phase != Published || got.Settle != DefaultSettle {
		t.Fatal(stored, got)
	}
	ref := id.String() + ".torrent"
	data, err := roots.Watch.ReadFile(ref)
	must(t, err)
	if string(data) != "original" {
		t.Fatal(string(data))
	}
	must(t, roots.Watch.Remove(ref))
	_, err = Submit(t.Context(), insert, roots, id, payload, 0)
	if !errors.Is(err, fs.ErrExist) {
		t.Fatal(err)
	}
	got, err = stored.Reconcile(roots)
	must(t, err)
	if got.Phase != Published {
		t.Fatal(got)
	}
	if _, err := roots.Watch.Lstat(ref); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	stored.TorrentSHA256[0] ^= 1
	got, err = stored.Reconcile(roots)
	if !errors.Is(err, ErrIndeterminate) || got.Phase != Indeterminate {
		t.Fatal(got, err)
	}
}

func TestUncertainIntentCannotDispatchOrImport(t *testing.T) {
	roots := Roots{tempRoot(t), tempRoot(t)}
	id := uuid.New()
	var stored Record
	_, err := Submit(t.Context(), insertFunc(func(r Record) error {
		stored = reload(t, r)
		return errors.New("commit acknowledgement lost")
	}), roots, id, []byte("payload"), 0)
	if err == nil {
		t.Fatal("accepted uncertain commit")
	}
	for _, name := range []string{id.String() + ".torrent", ".bonnyread-" + id.String()} {
		if _, err := roots.Watch.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(name, err)
		}
	}
	stored, err = stored.Reconcile(roots)
	if stored.Phase != Indeterminate || !errors.Is(err, ErrIndeterminate) {
		t.Fatal(stored, err)
	}
	must(t, roots.Completed.WriteFile(id.String(), []byte("data"), 0600))
	got, entry, err := stored.Poll(roots, time.Now())
	if entry != "" || err == nil || got.Baseline != (Baseline{}) {
		t.Fatal(got, entry, err)
	}
}

func TestManagedSettleSurvivesRestartAndInvalidates(t *testing.T) {
	roots := Roots{tempRoot(t), tempRoot(t)}
	id := uuid.New()
	r, err := Submit(t.Context(), insertFunc(func(Record) error { return nil }), roots, id, []byte("payload"), time.Minute)
	must(t, err)
	name := id.String() + ".mkv"
	must(t, roots.Completed.WriteFile(name, []byte("a"), 0600))
	start := time.Unix(1000, 0)
	poll := func(at int, want string, bad bool) {
		t.Helper()
		next, entry, err := reload(t, r).Poll(roots, start.Add(time.Duration(at)*time.Second))
		if entry != want || (err != nil) != bad {
			t.Fatal(at, entry, err)
		}
		r = next
	}
	poll(0, "", false)
	reopen := func(old *os.Root) *os.Root {
		newRoot, err := os.OpenRoot(old.Name())
		must(t, err)
		t.Cleanup(func() { newRoot.Close() })
		return newRoot
	}
	roots = Roots{reopen(roots.Watch), reopen(roots.Completed)}
	poll(59, "", false)
	poll(60, name, false)
	poll(10, "", false) // trusted clock rolled back
	must(t, roots.Completed.WriteFile("replacement", []byte("b"), 0600))
	must(t, roots.Completed.Rename("replacement", name))
	poll(70, "", false)
	poll(130, name, false)
	must(t, roots.Completed.WriteFile(id.String(), []byte("b"), 0600))
	poll(131, "", true)
	must(t, roots.Completed.Remove(id.String()))
	poll(132, "", false)
	for _, swapped := range []Roots{{tempRoot(t), roots.Completed}, {roots.Watch, tempRoot(t)}} {
		next, entry, err := r.Poll(swapped, start.Add(time.Hour))
		if err == nil || entry != "" || !next.Baseline.Since.IsZero() || next.Baseline.Tree != ([32]byte{}) {
			t.Fatal(next, entry, err)
		}
	}
}

func TestManagedPublishConflictBlocksCompletion(t *testing.T) {
	roots := Roots{tempRoot(t), tempRoot(t)}
	id := uuid.New()
	must(t, roots.Watch.WriteFile(id.String()+".torrent", []byte("occupied"), 0600))
	r, err := Submit(t.Context(), insertFunc(func(Record) error { return nil }), roots, id, []byte("new"), 0)
	if !errors.Is(err, fs.ErrExist) || r.Phase != Indeterminate {
		t.Fatal(r, err)
	}
	r, err = reload(t, r).Reconcile(roots)
	if !errors.Is(err, ErrIndeterminate) || r.Phase != Indeterminate {
		t.Fatal(r, err)
	}
	data, err := roots.Watch.ReadFile(id.String() + ".torrent")
	must(t, err)
	if string(data) != "occupied" {
		t.Fatal(string(data))
	}
}

func TestManagedReconcileRejectsUntrustedReceiptEntries(t *testing.T) {
	for _, kind := range []string{"claim symlink", "receipt symlink", "receipt file", "staged payload"} {
		t.Run(kind, func(t *testing.T) {
			roots := Roots{tempRoot(t), tempRoot(t)}
			id := uuid.New()
			var intent Record
			_, err := Submit(t.Context(), insertFunc(func(r Record) error {
				intent = r
				return errors.New("interrupted before publication")
			}), roots, id, []byte("payload"), 0)
			if err == nil {
				t.Fatal("expected an unresolved intent")
			}
			claim := claimName(id)
			receipt := filepath.Join(claim, receiptName(intent.TorrentSHA256))
			switch kind {
			case "claim symlink":
				must(t, roots.Watch.MkdirAll(filepath.Join("other", receiptName(intent.TorrentSHA256)), 0700))
				must(t, roots.Watch.Symlink("other", claim))
			case "receipt symlink":
				must(t, roots.Watch.Mkdir(claim, 0700))
				must(t, roots.Watch.Mkdir("other", 0700))
				must(t, roots.Watch.Symlink("../other", receipt))
			case "receipt file":
				must(t, roots.Watch.Mkdir(claim, 0700))
				must(t, roots.Watch.WriteFile(receipt, nil, 0600))
			case "staged payload":
				must(t, roots.Watch.Mkdir(claim, 0700))
				must(t, roots.Watch.WriteFile(filepath.Join(claim, "payload"), []byte("payload"), 0600))
			}
			next, err := intent.Reconcile(roots)
			if next.Phase != Indeterminate || !errors.Is(err, ErrIndeterminate) {
				t.Fatal(next.Phase, err)
			}
			if _, err := roots.Watch.Lstat(id.String() + ".torrent"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
		})
	}
}

func TestManagedPinsOpenRootsAcrossPathReplacement(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, "watch")
	must(t, os.Mkdir(path, 0700))
	watch, err := os.OpenRoot(path)
	must(t, err)
	t.Cleanup(func() { watch.Close() })

	roots := Roots{watch, tempRoot(t)}
	id := uuid.New()
	var intent Record
	got, err := Submit(t.Context(), insertFunc(func(r Record) error {
		intent = r
		must(t, os.Rename(path, filepath.Join(parent, "original")))
		must(t, os.Mkdir(path, 0700))
		return nil
	}), roots, id, []byte("payload"), 0)
	must(t, err)
	if got.Phase != Published {
		t.Fatal(got.Phase)
	}
	replacement, err := os.OpenRoot(path)
	must(t, err)
	t.Cleanup(func() { replacement.Close() })
	ref := id.String() + ".torrent"
	if _, err := replacement.Lstat(ref); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	got, err = intent.Reconcile(roots)
	must(t, err)
	if got.Phase != Published {
		t.Fatal(got.Phase)
	}

	// A receipt with the same name on the replacement does not prove anything
	// about the directory originally recorded in the intent.
	must(t, replacement.MkdirAll(filepath.Join(claimName(id), receiptName(intent.TorrentSHA256)), 0700))
	got, err = intent.Reconcile(Roots{replacement, roots.Completed})
	if got.Phase != Indeterminate || err == nil {
		t.Fatal(got.Phase, err)
	}
}

func TestManagedAbsenceClearsSettleAcrossClockRollback(t *testing.T) {
	roots := Roots{tempRoot(t), tempRoot(t)}
	id := uuid.New()
	record, err := Submit(t.Context(), insertFunc(func(Record) error { return nil }), roots, id, []byte("payload"), time.Minute)
	must(t, err)
	name := id.String()
	start := time.Unix(1000, 0)
	poll := func(second int, want string) {
		t.Helper()
		next, entry, err := reload(t, record).Poll(roots, start.Add(time.Duration(second)*time.Second))
		must(t, err)
		if entry != want {
			t.Fatalf("at %d: entry %q, want %q", second, entry, want)
		}
		record = next
	}
	must(t, roots.Completed.WriteFile(name, []byte("content"), 0600))
	poll(0, "")
	poll(60, name)
	must(t, roots.Completed.Rename(name, "away"))
	poll(150, "")
	must(t, roots.Completed.Rename("away", name))
	poll(70, "")
	poll(130, "")
	poll(150, "")
	poll(209, "")
	poll(210, name)
}
