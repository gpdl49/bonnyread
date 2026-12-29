package main

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func TestBackupRestoreCommand(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	t.Setenv("BONNYREAD_STATE_DIR", dir)
	t.Setenv("BONNYREAD_ADOPTION_ROOTS", "")
	live, err := store.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := live.Close(); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "manual.tar.zst")
	if err := run(ctx, []string{"backup", archive}); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{
		{"backup", "restore"},
		{"backup", "restore", "--archive"},
		{"backup", "restore", "--archive", archive, "extra"},
		{"backup"},
		{"restore", "--archive", archive},
	} {
		if err := runBackupCommand(ctx, args, nil); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}

	running, err := storage.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := runRestore(ctx, []string{"--archive", archive}, io.Discard); !errors.Is(err, storage.ErrWriterActive) {
		t.Fatalf("restore beside running service returned %v", err)
	}
	if err := running.Close(); err != nil {
		t.Fatal(err)
	}

	if err := run(ctx, []string{"backup", "restore", "--archive", archive}); err != nil {
		t.Fatal(err)
	}
	if !backup.RestorePending(dir) {
		t.Fatal("restore was not staged")
	}
	if err := run(ctx, []string{"backup", filepath.Join(t.TempDir(), "second.tar.zst")}); !errors.Is(err, backup.ErrRestorePending) {
		t.Fatalf("backup with a pending restore returned %v", err)
	}
	if _, err := backup.ApplyPendingRestore(ctx, dir, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestBinarySchemaVersions(t *testing.T) {
	versions, err := binarySchemaVersions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) < 2 || versions[0] >= versions[len(versions)-1] {
		t.Fatalf("versions %v", versions)
	}
}
