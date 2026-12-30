package placement

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestWitnessReadsContentOnlyToRevalidateChangedIdentity(t *testing.T) {
	var bytesRead int64
	payload := "verified payload"
	count := func() (Fingerprint, error) {
		reader := strings.NewReader(payload)
		got, err := copyFingerprint(t.Context(), io.Discard, reader)
		bytesRead += int64(len(payload) - reader.Len())
		return got, err
	}
	fingerprint, err := count()
	if err != nil {
		t.Fatal(err)
	}
	bytesRead = 0
	witness := model.FileWitness{Key: "before", ModifiedNS: 123, Size: int64(len(payload))}
	current := witness
	if err := verifyWitness(current, Fingerprint{Size: fingerprint.Size}, &witness, true, count); err != nil || bytesRead != 0 {
		t.Fatalf("unchanged rename read %d bytes: %v", bytesRead, err)
	}
	current.Key = "after"
	for range 3 {
		if err := verifyWitness(current, fingerprint, &witness, false, count); err != nil {
			t.Fatal(err)
		}
	}
	if bytesRead != int64(len(payload)) {
		t.Fatalf("changed witness read %d bytes, want %d", bytesRead, len(payload))
	}
}

func TestRenameSourceUsesOwnedStageAfterIdentityChanges(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("original.mkv", []byte("movie"), 0600); err != nil {
		t.Fatal(err)
	}
	witness, err := ReadWitness(root, "original.mkv")
	if err != nil {
		t.Fatal(err)
	}
	want := Fingerprint{Size: witness.Size}
	ctx := t.Context()
	if err := StageLibraryMove(ctx, root, "test", "original.mkv", "new.mkv", want, witness); err != nil {
		t.Fatal(err)
	}
	witness.Key = "prior mount"
	if err := VerifyLibraryMoveSource(ctx, root, "test", "original.mkv", "new.mkv", want, witness); err != nil {
		t.Fatal(err)
	}
	if err := root.Remove("original.mkv"); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("original.mkv", []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyLibraryMoveSource(ctx, root, "test", "original.mkv", "new.mkv", want, witness); !errors.Is(err, ErrConflict) {
		t.Fatalf("unrelated original verified: %v", err)
	}
}

func TestUndoRenameKeepsLastCopiesAndReportsUnverifiedPublication(t *testing.T) {
	for _, tc := range []struct {
		name       string
		noOriginal bool
		remounted  bool
		duplicate  bool
	}{
		{name: "lost original and retired names", noOriginal: true},
		{name: "lost original and retired names after remount", noOriginal: true, remounted: true},
		{name: "restored after remount", remounted: true},
		{name: "separate publication after remount", remounted: true, duplicate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const from, to, id, payload = "before.mkv", "after.mkv", "rename", "movie"
			path, marker := markedLibrary(t)
			root, err := OpenLibrary(path)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(root.WriteFile(from, []byte(payload), 0600))
			modified := time.Unix(1700000000, 0)
			must(root.Chtimes(from, modified, modified))
			saved, err := ReadWitness(root, from)
			must(err)
			want := Fingerprint{Size: saved.Size}
			ctx := t.Context()
			must(StageLibraryMove(ctx, root, id, from, to, want, saved))
			must(Retire(path, marker, from, id))
			must(PublishLibraryMove(ctx, root, id, to, want, saved))
			if tc.noOriginal {
				must(root.Remove(RetiredName(from, id)))
			}
			if tc.remounted {
				saved.Key = "prior mount"
			}
			if tc.duplicate {
				must(root.Remove(to))
				must(root.WriteFile(to, []byte(payload), 0600))
				must(root.Chtimes(to, modified, modified))
			}

			err = UndoLibraryMove(ctx, root, id, from, to, want, saved)
			conflict := tc.noOriginal || tc.duplicate
			if conflict && !errors.Is(err, ErrConflict) || !conflict && err != nil {
				t.Fatalf("undo returned %v, want conflict = %v", err, conflict)
			}
			check := func(name string, present bool) {
				t.Helper()
				bytes, err := root.ReadFile(name)
				if present && (err != nil || string(bytes) != payload) || !present && !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("%s = %q, %v, want present = %v", name, bytes, err, present)
				}
			}
			check(from, !tc.noOriginal)
			check(to, conflict)
			check(libraryMoveStage(id, to), conflict)
			check(RetiredName(from, id), false)
		})
	}
}

func TestUndoCaseOnlyRenameAfterPublication(t *testing.T) {
	for _, tc := range []struct {
		name      string
		sensitive bool
	}{{"case-sensitive", true}, {"case-insensitive", false}} {
		t.Run(tc.name, func(t *testing.T) {
			const from, to, id, payload = "Before.mkv", "before.mkv", "rename", "movie"
			path, marker := markedLibrary(t)
			root, err := OpenLibrary(path)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(root.WriteFile(from, []byte(payload), 0600))
			_, err = root.Lstat(to)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if errors.Is(err, os.ErrNotExist) != tc.sensitive {
				t.Skip("test filesystem does not use this case behavior")
			}
			saved, err := ReadWitness(root, from)
			must(err)
			want := Fingerprint{Size: saved.Size}
			ctx := t.Context()
			must(StageLibraryMove(ctx, root, id, from, to, want, saved))
			must(Retire(path, marker, from, id))
			must(PublishLibraryMove(ctx, root, id, to, want, saved))
			checkEntries := func(visible string, hidden bool) {
				t.Helper()
				entries, err := os.ReadDir(path)
				must(err)
				for _, name := range []string{from, to, libraryMoveStage(id, to), RetiredName(from, id)} {
					var present bool
					for _, entry := range entries {
						present = present || entry.Name() == name
					}
					want := name == visible || hidden && name != from && name != to
					if present != want {
						t.Errorf("directory entry %q present = %v, want %v", name, present, want)
					}
				}
			}
			checkEntries(to, true)
			must(UndoLibraryMove(ctx, root, id, from, to, want, saved))
			must(UndoLibraryMove(ctx, root, id, from, to, want, saved))
			checkEntries(from, false)
			content, err := root.ReadFile(from)
			if err != nil || string(content) != payload {
				t.Fatalf("restored original = %q: %v", content, err)
			}
		})
	}
}

func TestJournalReadsOnlyNewPayloadAndChangedPublication(t *testing.T) {
	f := newTransferFixture(t, ModeRelease)
	effect := f.effect
	effect.Methods = []Method{MethodRename}
	root, err := OpenLibrary(f.library)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("incumbent.mkv", []byte("previous movie"), 0600); err != nil {
		t.Fatal(err)
	}
	old, err := ReadWitness(root, "incumbent.mkv")
	if err != nil {
		t.Fatal(err)
	}
	var bytesRead int
	ctx := context.WithValue(t.Context(), contentReadCounterKey{}, func(n int) { bytesRead += n })
	journal := &TransferJournal{}
	journal.Select = func(stage StagedTransfer) error {
		journal.Selected = &stage
		return nil
	}
	journal.Transformed = func() error { return nil }
	journal.Published = func() error {
		journal.Retired = true
		return nil
	}
	effect.Journal = journal
	effect.BeforePublish = func(seen bool) error {
		if seen {
			return nil
		}
		if err := VerifyWitness(ctx, root, "incumbent.mkv", Fingerprint{Size: old.Size}, &old, false); err != nil {
			return err
		}
		return Retire(f.library, effect.RootMarker, "incumbent.mkv", effect.ID)
	}
	if _, err := f.roots.Commit(ctx, effect); err != nil {
		t.Fatal(err)
	}
	if bytesRead != int(effect.Fingerprint.Size) {
		t.Fatalf("same-filesystem placement read %d bytes, want %d payload bytes and no incumbent bytes", bytesRead, effect.Fingerprint.Size)
	}
	bytesRead = 0
	if _, err := f.roots.Commit(ctx, effect); err != nil || bytesRead != 0 {
		t.Fatalf("unchanged replay read %d bytes: %v", bytesRead, err)
	}
	if err := root.Remove(effect.Destination); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(effect.Destination, []byte("fixture payload"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := f.roots.Commit(ctx, effect); err != nil {
			t.Fatal(err)
		}
	}
	if bytesRead != int(effect.Fingerprint.Size) {
		t.Fatalf("changed inode replay read %d bytes, want %d", bytesRead, effect.Fingerprint.Size)
	}
}

func TestLibraryRenameReadsNoContent(t *testing.T) {
	path, marker := markedLibrary(t)
	root, err := OpenLibrary(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("before.mkv", []byte("movie"), 0600); err != nil {
		t.Fatal(err)
	}
	witness, err := ReadWitness(root, "before.mkv")
	if err != nil {
		t.Fatal(err)
	}
	want := Fingerprint{Size: witness.Size}
	var bytesRead int
	ctx := context.WithValue(t.Context(), contentReadCounterKey{}, func(n int) { bytesRead += n })
	const id = "rename"
	if err := StageLibraryMove(ctx, root, id, "before.mkv", "after.mkv", want, witness); err != nil {
		t.Fatal(err)
	}
	if err := VerifyLibraryMoveSource(ctx, root, id, "before.mkv", "after.mkv", want, witness); err != nil {
		t.Fatal(err)
	}
	if err := Retire(path, marker, "before.mkv", id); err != nil {
		t.Fatal(err)
	}
	if err := PublishLibraryMove(ctx, root, id, "after.mkv", want, witness); err != nil {
		t.Fatal(err)
	}
	if err := VerifyWitness(ctx, root, "after.mkv", want, &witness, true); err != nil {
		t.Fatal(err)
	}
	if err := CleanLibraryMove(ctx, root, id, "before.mkv", "after.mkv", want, witness); err != nil {
		t.Fatal(err)
	}
	if bytesRead != 0 {
		t.Fatalf("rename read %d bytes of file content", bytesRead)
	}
}
