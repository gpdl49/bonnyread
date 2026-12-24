package libraryadoption

import (
	"errors"
	"testing"
)

func TestWindowsAdoptionFailsClosed(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	if lib, err := Open(ctx, []string{dir}); lib != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Open with roots = %v, %v", lib, err)
	}

	empty, err := Open(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := empty.CheckWrite(ctx, dir); err != nil {
		t.Fatalf("CheckWrite without adoption roots: %v", err)
	}

	lib := empty.WithRegisteredRoots([]RegisteredRoot{{Path: dir, ID: "existing"}}, nil)
	if _, err := lib.Scan(ctx); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Scan with registered roots: %v", err)
	}
	if err := lib.CheckWrite(ctx, dir); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("CheckWrite with registered roots: %v", err)
	}
	if lib.Current(ctx, Candidate{RootID: "existing"}) {
		t.Fatal("candidate cannot be verified")
	}
}
