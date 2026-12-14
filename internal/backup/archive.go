package backup

import (
	"archive/tar"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"
	_ "modernc.org/sqlite"
)

// CreatePhysicalSQLite packs a consistent SQLite snapshot into destination.
// The outer file is a zstd stream of a tar archive with manifest.json and bonnyread.db.
func CreatePhysicalSQLite(ctx context.Context, db *sql.DB, destination string, meta Meta) error {
	if db == nil {
		return errors.New("database is required")
	}
	destination, err := filepath.Abs(destination)
	if err != nil {
		return err
	}
	if err := ensureAbsent(destination); err != nil {
		return err
	}
	directory := filepath.Dir(destination)
	if err := os.MkdirAll(directory, 0750); err != nil {
		return fmt.Errorf("create backup directory: %w", err)
	}

	dbStaging, err := os.CreateTemp(directory, stagingPrefix+"db-*")
	if err != nil {
		return fmt.Errorf("stage sqlite backup: %w", err)
	}
	dbPath := dbStaging.Name()
	_ = dbStaging.Close()
	defer os.Remove(dbPath)

	if testHookBeforeVacuum != nil {
		if err := testHookBeforeVacuum(); err != nil {
			return err
		}
	}
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", dbPath); err != nil {
		return fmt.Errorf("vacuum into backup: %w", err)
	}
	if testHookAfterVacuum != nil {
		if err := testHookAfterVacuum(); err != nil {
			return err
		}
	}

	manifest := meta.manifest()
	manifestJSON, err := encodeManifest(manifest)
	if err != nil {
		return err
	}

	archiveStaging, err := os.CreateTemp(directory, stagingPrefix+"*")
	if err != nil {
		return fmt.Errorf("stage backup archive: %w", err)
	}
	archivePath := archiveStaging.Name()
	defer func() {
		_ = archiveStaging.Close()
		os.Remove(archivePath)
	}()

	encoder, err := zstd.NewWriter(archiveStaging)
	if err != nil {
		return fmt.Errorf("compress backup archive: %w", err)
	}
	writer := tar.NewWriter(encoder)
	if err := writeTarMember(writer, ManifestName, manifestJSON, 0600); err != nil {
		return err
	}
	dbFile, err := os.Open(dbPath)
	if err != nil {
		return fmt.Errorf("open staged database: %w", err)
	}
	defer dbFile.Close()
	info, err := dbFile.Stat()
	if err != nil {
		return err
	}
	if err := writeTarMemberFromFile(writer, ArchiveDatabaseName, dbFile, info.Size(), 0600); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("finalize tar archive: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return fmt.Errorf("finalize compression: %w", err)
	}
	if testHookBeforePublish != nil {
		if err := testHookBeforePublish(); err != nil {
			return err
		}
	}
	if err := archiveStaging.Sync(); err != nil {
		return fmt.Errorf("sync backup archive: %w", err)
	}
	if err := publishAtomic(archivePath, destination); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrExists
		}
		return err
	}
	return nil
}

// Open reads a physical SQLite backup archive from path.
func Open(path string) (Manifest, error) {
	file, err := os.Open(path)
	if err != nil {
		return Manifest{}, err
	}
	defer file.Close()
	manifest, err := readManifest(file)
	if err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

// ValidateArchive checks manifest policy and sqlite integrity without touching a live database.
func ValidateArchive(ctx context.Context, path, binarySchemaVersion string) error {
	manifest, err := Open(path)
	if err != nil {
		return err
	}
	if err := manifest.validate(binarySchemaVersion, DialectSQLite); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "bonnyread-backup-validate-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	dbPath, err := Extract(ctx, path, dir)
	if err != nil {
		return err
	}
	return IntegrityCheck(ctx, dbPath)
}

// Extract unpacks manifest.json and the database member into directory.
func Extract(ctx context.Context, archivePath, directory string) (dbPath string, err error) {
	file, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer file.Close()

	decoder, err := zstd.NewReader(file)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrCorruptArchive, err)
	}
	defer decoder.Close()

	tarReader := tar.NewReader(decoder)
	var (
		manifest      Manifest
		gotManifest   bool
		gotDatabase   bool
		dbDestination string
	)
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		default:
		}
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrCorruptArchive, err)
		}
		if header.Typeflag != tar.TypeReg {
			return "", fmt.Errorf("%w: unexpected tar type %c for %q", ErrCorruptArchive, header.Typeflag, header.Name)
		}
		switch header.Name {
		case ManifestName:
			if gotManifest {
				return "", fmt.Errorf("%w: duplicate %s", ErrCorruptArchive, ManifestName)
			}
			raw, err := io.ReadAll(io.LimitReader(tarReader, header.Size))
			if err != nil {
				return "", fmt.Errorf("%w: %v", ErrCorruptArchive, err)
			}
			manifest, err = decodeManifest(raw)
			if err != nil {
				return "", err
			}
			gotManifest = true
		case ArchiveDatabaseName:
			if gotDatabase {
				return "", fmt.Errorf("%w: duplicate database member", ErrCorruptArchive)
			}
			dbDestination = filepath.Join(directory, ArchiveDatabaseName)
			out, err := os.OpenFile(dbDestination, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
			if err != nil {
				return "", err
			}
			if _, err := io.Copy(out, io.LimitReader(tarReader, header.Size)); err != nil {
				_ = out.Close()
				return "", fmt.Errorf("%w: %v", ErrCorruptArchive, err)
			}
			if err := out.Close(); err != nil {
				return "", err
			}
			gotDatabase = true
		default:
			return "", fmt.Errorf("%w: unexpected member %q", ErrCorruptArchive, header.Name)
		}
	}
	if !gotManifest || !gotDatabase {
		return "", fmt.Errorf("%w: incomplete archive", ErrCorruptArchive)
	}
	if err := manifest.validate("", DialectSQLite); err != nil {
		return "", err
	}
	return dbDestination, nil
}

// IntegrityCheck runs PRAGMA integrity_check on dbPath.
func IntegrityCheck(ctx context.Context, dbPath string) error {
	dsn := (&urlPath{path: dbPath}).sqliteURL()
	checkDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer checkDB.Close()
	var result string
	if err := checkDB.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("%w: %s", ErrIntegrity, result)
	}
	return nil
}

func readManifest(file *os.File) (Manifest, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return Manifest{}, err
	}
	decoder, err := zstd.NewReader(file)
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: %v", ErrCorruptArchive, err)
	}
	defer decoder.Close()
	tarReader := tar.NewReader(decoder)
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			return Manifest{}, fmt.Errorf("%w: missing %s", ErrCorruptArchive, ManifestName)
		}
		if err != nil {
			return Manifest{}, fmt.Errorf("%w: %v", ErrCorruptArchive, err)
		}
		if header.Name != ManifestName {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(tarReader, header.Size))
		if err != nil {
			return Manifest{}, fmt.Errorf("%w: %v", ErrCorruptArchive, err)
		}
		return decodeManifest(raw)
	}
}

func writeTarMember(writer *tar.Writer, name string, payload []byte, mode int64) error {
	header := &tar.Header{
		Name:   name,
		Mode:   mode,
		Size:   int64(len(payload)),
		Format: tar.FormatUSTAR,
	}
	if err := writer.WriteHeader(header); err != nil {
		return fmt.Errorf("write tar header for %s: %w", name, err)
	}
	if _, err := writer.Write(payload); err != nil {
		return fmt.Errorf("write tar payload for %s: %w", name, err)
	}
	return nil
}

func writeTarMemberFromFile(writer *tar.Writer, name string, file *os.File, size, mode int64) error {
	header := &tar.Header{
		Name:   name,
		Mode:   mode,
		Size:   size,
		Format: tar.FormatUSTAR,
	}
	if err := writer.WriteHeader(header); err != nil {
		return fmt.Errorf("write tar header for %s: %w", name, err)
	}
	if _, err := io.Copy(writer, file); err != nil {
		return fmt.Errorf("write tar payload for %s: %w", name, err)
	}
	return nil
}

func ensureAbsent(destination string) error {
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("%w: %v", ErrExists, destination)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// test hooks used by failure-path tests.
var (
	testHookBeforeVacuum  func() error
	testHookAfterVacuum   func() error
	testHookBeforePublish func() error
)
