package placement

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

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
