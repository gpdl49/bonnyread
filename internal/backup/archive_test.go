package backup

import (
	"archive/tar"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/klauspost/compress/zstd"
	_ "modernc.org/sqlite"
)

func TestCreatePhysicalSQLiteRoundTrip(t *testing.T) {
	ctx := context.Background()
	source, err := storage.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if _, err := source.DB.ExecContext(ctx, "CREATE TABLE backup_probe (id INTEGER PRIMARY KEY, v TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := source.DB.ExecContext(ctx, "INSERT INTO backup_probe (v) VALUES ('before')"); err != nil {
		t.Fatal(err)
	}
	meta := Meta{
		AppVersion:    "0.0.0-test",
		SchemaVersion: "20261212161723",
		Node:          "test-node",
		Kind:          KindManual,
		CreatedAt:     time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC),
	}
	backupDir := t.TempDir()
	destination := filepath.Join(backupDir, ArchiveFilename(meta.AppVersion, meta.CreatedAt))
	if err := CreatePhysicalSQLite(ctx, source.DB, destination, meta); err != nil {
		t.Fatal(err)
	}
	manifest, err := Open(destination)
	if err != nil {
		t.Fatal(err)
	}
	if manifest != meta.manifest() {
		t.Fatalf("manifest mismatch:\nhave %+v\nwant %+v", manifest, meta.manifest())
	}
	if err := ValidateArchive(ctx, destination, meta.SchemaVersion); err != nil {
		t.Fatal(err)
	}
	extractDir := t.TempDir()
	dbPath, err := Extract(ctx, destination, extractDir)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := sql.Open("sqlite", urlPath{path: dbPath}.sqliteURL())
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var value string
	if err := restored.QueryRowContext(ctx, "SELECT v FROM backup_probe").Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != "before" {
		t.Fatalf("got row %q, want before", value)
	}
	if _, err := source.DB.ExecContext(ctx, "INSERT INTO backup_probe (v) VALUES ('after backup')"); err != nil {
		t.Fatal(err)
	}
	if err := restored.QueryRowContext(ctx, "SELECT count(*) FROM backup_probe").Scan(new(int)); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := restored.QueryRowContext(ctx, "SELECT count(*) FROM backup_probe").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("snapshot saw %d rows, want 1", count)
	}
}

func TestCreatePhysicalSQLiteWALCommittedAfterBackup(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	source, err := storage.Open(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.DB.ExecContext(ctx, "CREATE TABLE wal_probe (v TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := source.DB.ExecContext(ctx, "INSERT INTO wal_probe VALUES ('walty')"); err != nil {
		t.Fatal(err)
	}
	walPath := filepath.Join(directory, storage.DatabaseName+"-wal")
	if _, err := os.Stat(walPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	meta := Meta{AppVersion: "test", SchemaVersion: "0", Node: "n"}
	destination := filepath.Join(t.TempDir(), "archive.tar.zst")
	if err := CreatePhysicalSQLite(ctx, source.DB, destination, meta); err != nil {
		t.Fatal(err)
	}
	if _, err := source.DB.ExecContext(ctx, "INSERT INTO wal_probe VALUES ('later')"); err != nil {
		t.Fatal(err)
	}
	extractDir := t.TempDir()
	dbPath, err := Extract(ctx, destination, extractDir)
	if err != nil {
		t.Fatal(err)
	}
	probe, err := sql.Open("sqlite", urlPath{path: dbPath}.sqliteURL())
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	var count int
	if err := probe.QueryRowContext(ctx, "SELECT count(*) FROM wal_probe").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("backup rows %d, want 1", count)
	}
}

func TestCreatePhysicalSQLiteUncommittedHidden(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	writer, err := storage.Open(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.DB.ExecContext(ctx, "CREATE TABLE hidden (v TEXT)"); err != nil {
		t.Fatal(err)
	}
	tx, err := writer.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO hidden VALUES ('ghost')"); err != nil {
		t.Fatal(err)
	}

	packer, err := openSQLite(filepath.Join(directory, storage.DatabaseName))
	if err != nil {
		t.Fatal(err)
	}
	defer packer.Close()
	destination := filepath.Join(t.TempDir(), "ghost.tar.zst")
	if err := CreatePhysicalSQLite(ctx, packer, destination, Meta{AppVersion: "t", SchemaVersion: "0", Node: "n"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	extractDir := t.TempDir()
	dbPath, err := Extract(ctx, destination, extractDir)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := sql.Open("sqlite", urlPath{path: dbPath}.sqliteURL())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var count int
	if err := reader.QueryRowContext(ctx, "SELECT count(*) FROM hidden").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("snapshot leaked uncommitted row: count=%d", count)
	}
}

func TestCreatePhysicalSQLiteNoOverwrite(t *testing.T) {
	ctx := context.Background()
	source, err := storage.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	meta := Meta{AppVersion: "test", SchemaVersion: "0", Node: "n"}
	destination := filepath.Join(t.TempDir(), "once.tar.zst")
	if err := CreatePhysicalSQLite(ctx, source.DB, destination, meta); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if err := CreatePhysicalSQLite(ctx, source.DB, destination, meta); !errors.Is(err, ErrExists) {
		t.Fatalf("second create returned %v", err)
	}
	after, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("archive was modified on duplicate create")
	}
}

func TestValidateRejectsNewerSchema(t *testing.T) {
	ctx := context.Background()
	source, err := storage.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	meta := Meta{AppVersion: "test", SchemaVersion: "99999999999999", Node: "n"}
	destination := filepath.Join(t.TempDir(), "future.tar.zst")
	if err := CreatePhysicalSQLite(ctx, source.DB, destination, meta); err != nil {
		t.Fatal(err)
	}
	if err := ValidateArchive(ctx, destination, "20261212161723"); !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("validate returned %v", err)
	}
}

func TestFailureLeavesNoPublishedArchive(t *testing.T) {
	ctx := context.Background()
	source, err := storage.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	backupDir := t.TempDir()
	destination := filepath.Join(backupDir, "fail.tar.zst")
	t.Cleanup(func() {
		testHookBeforeVacuum = nil
		testHookAfterVacuum = nil
		testHookBeforePublish = nil
	})

	testHookBeforeVacuum = func() error { return errors.New("vacuum blocked") }
	if err := CreatePhysicalSQLite(ctx, source.DB, destination, Meta{AppVersion: "t", SchemaVersion: "0", Node: "n"}); err == nil {
		t.Fatal("expected vacuum failure")
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published archive after vacuum failure: %v", err)
	}
	if temps, _ := filepath.Glob(filepath.Join(backupDir, stagingPrefix+"*")); len(temps) != 0 {
		t.Fatalf("leftover temps %v", temps)
	}

	testHookBeforeVacuum = nil
	testHookBeforePublish = func() error { return errors.New("publish blocked") }
	if err := CreatePhysicalSQLite(ctx, source.DB, destination, Meta{AppVersion: "t", SchemaVersion: "0", Node: "n"}); err == nil {
		t.Fatal("expected publish failure")
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published archive after publish failure: %v", err)
	}
	if temps, _ := filepath.Glob(filepath.Join(backupDir, stagingPrefix+"*")); len(temps) != 0 {
		t.Fatalf("leftover temps %v", temps)
	}
}

func TestCorruptArchiveRejected(t *testing.T) {
	ctx := context.Background()
	source, err := storage.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	destination := filepath.Join(t.TempDir(), "good.tar.zst")
	if err := CreatePhysicalSQLite(ctx, source.DB, destination, Meta{AppVersion: "t", SchemaVersion: "0", Node: "n"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	truncated := filepath.Join(t.TempDir(), "trunc.tar.zst")
	if err := os.WriteFile(truncated, raw[:len(raw)/2], 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(truncated); err == nil {
		t.Fatal("truncated archive opened")
	}
	extractDir := t.TempDir()
	if _, err := Extract(ctx, truncated, extractDir); err == nil {
		t.Fatal("truncated extract succeeded")
	}

	garbage := filepath.Join(t.TempDir(), "garbage.tar.zst")
	if err := os.WriteFile(garbage, []byte("not zstd"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(garbage); err == nil {
		t.Fatal("garbage archive opened")
	}
}

func TestArchiveMemberOrder(t *testing.T) {
	ctx := context.Background()
	source, err := storage.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	destination := filepath.Join(t.TempDir(), "order.tar.zst")
	if err := CreatePhysicalSQLite(ctx, source.DB, destination, Meta{AppVersion: "t", SchemaVersion: "0", Node: "n"}); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoder, err := zstd.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer decoder.Close()
	tarReader := tar.NewReader(decoder)
	var names []string
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, header.Name)
	}
	want := []string{ManifestName, ArchiveDatabaseName}
	if len(names) != len(want) {
		t.Fatalf("members %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("member order %v, want %v", names, want)
		}
	}
}

func openSQLite(path string) (*sql.DB, error) {
	query := url.Values{
		"_pragma": {"busy_timeout(5000)", "foreign_keys(1)", "journal_mode(WAL)", "synchronous(FULL)"},
		"_txlock": {"immediate"},
	}
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}
