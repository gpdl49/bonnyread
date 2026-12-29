package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"
)

const (
	// MaxManifestBytes bounds manifest.json inside an archive.
	MaxManifestBytes = 64 << 10
	// DefaultMaxDatabaseBytes bounds the uncompressed database member.
	DefaultMaxDatabaseBytes int64 = 64 << 30
	// maxTrailingBytes bounds tar padding after the end-of-archive marker.
	maxTrailingBytes = 1 << 20
	// maxDecoderWindow bounds zstd decoder memory; Bonnyread's encoder uses far less.
	maxDecoderWindow = 64 << 20
)

var (
	// ErrEncryptedArchive means the archive is age ciphertext or flags itself as encrypted.
	ErrEncryptedArchive = errors.New("backup requires a valid passphrase")
	// ErrArchiveLimit means a member or the archive exceeds a configured bound.
	ErrArchiveLimit = errors.New("backup archive exceeds a size or entry limit")
	// ErrUnsafeMember means a tar entry has an unexpected name or type.
	ErrUnsafeMember = errors.New("backup archive contains an unsafe or unexpected member")
)

const ageHeader = "age-encryption.org/"

type extractLimits struct {
	maxDatabase int64
	passphrase  string
}

type extracted struct {
	manifest Manifest
	dbPath   string
	sha256   string
	size     int64
}

// extractArchive reads a physical archive strictly: manifest.json first, then
// bonnyread.db, both regular files with exact names and bounded sizes, and a
// complete zstd stream. The database is written to directory/bonnyread.db and
// synced. The manifest is validated for format, dialect and encryption.
func extractArchive(ctx context.Context, archivePath, directory string, limits extractLimits) (extracted, error) {
	if limits.maxDatabase <= 0 {
		limits.maxDatabase = DefaultMaxDatabaseBytes
	}
	file, err := os.Open(archivePath)
	if err != nil {
		return extracted{}, err
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil {
		return extracted{}, err
	} else if !info.Mode().IsRegular() {
		return extracted{}, fmt.Errorf("backup archive %q is not a regular file", archivePath)
	}
	source, encrypted, err := decryptArchive(file, limits.passphrase)
	if err != nil {
		return extracted{}, err
	}

	decoder, err := zstd.NewReader(source, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(maxDecoderWindow))
	if err != nil {
		return extracted{}, fmt.Errorf("%w: %v", ErrCorruptArchive, err)
	}
	defer decoder.Close()
	stream := &contextReader{ctx: ctx, reader: decoder}
	tarReader := tar.NewReader(stream)

	manifest, err := readArchiveManifest(tarReader, encrypted)
	if err != nil {
		return extracted{}, err
	}
	if err := manifest.validate("", DialectSQLite); err != nil {
		return extracted{}, err
	}
	header, err := tarReader.Next()
	if err != nil {
		return extracted{}, fmt.Errorf("%w: database member: %v", ErrCorruptArchive, err)
	}
	if err := checkMember(header, ArchiveDatabaseName, limits.maxDatabase); err != nil {
		return extracted{}, err
	}
	path := filepath.Join(directory, ArchiveDatabaseName)
	hash, err := writeMember(path, tarReader, header.Size)
	if err != nil {
		return extracted{}, err
	}
	if err := finishArchive(tarReader, stream); err != nil {
		return extracted{}, err
	}
	return extracted{manifest: manifest, dbPath: path, sha256: hash, size: header.Size}, nil
}

func checkMember(header *tar.Header, name string, limit int64) error {
	if header.Name != name || header.Typeflag != tar.TypeReg || header.Linkname != "" {
		return fmt.Errorf("%w: expected regular %s", ErrUnsafeMember, name)
	}
	if header.Size < 0 || header.Size > limit {
		return fmt.Errorf("%w: %s is %d bytes (limit %d)", ErrArchiveLimit, name, header.Size, limit)
	}
	return nil
}

func readArchiveManifest(reader *tar.Reader, encrypted bool) (Manifest, error) {
	header, err := reader.Next()
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: manifest: %v", ErrCorruptArchive, err)
	}
	if err := checkMember(header, ManifestName, MaxManifestBytes); err != nil {
		return Manifest{}, err
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		return Manifest{}, fmt.Errorf("%w: manifest: %v", ErrCorruptArchive, err)
	}
	manifest, err := decodeManifest(raw)
	if err != nil {
		return Manifest{}, err
	}
	if manifest.Encrypted != encrypted {
		return Manifest{}, fmt.Errorf("%w: manifest encryption flag differs from archive", ErrEncryptedArchive)
	}
	return manifest, nil
}

func finishArchive(reader *tar.Reader, stream io.Reader) error {
	header, err := reader.Next()
	if err == nil {
		return fmt.Errorf("%w: unexpected member %q", ErrArchiveLimit, header.Name)
	}
	if !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: %v", ErrCorruptArchive, err)
	}
	// Drain the stream so a truncated final zstd block or a missing frame
	// checksum is detected, and refuse data hidden after the tar trailer.
	trailing, err := io.ReadAll(io.LimitReader(stream, maxTrailingBytes+1))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorruptArchive, err)
	}
	if len(trailing) > maxTrailingBytes || bytes.ContainsFunc(trailing, func(r rune) bool { return r != 0 }) {
		return fmt.Errorf("%w: data after tar end-of-archive", ErrUnsafeMember)
	}
	return nil
}

func writeMember(path string, source io.Reader, size int64) (string, error) {
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(out, hash), source)
	if err == nil && written != size {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		_ = out.Close()
		return "", fmt.Errorf("%w: %v", ErrCorruptArchive, err)
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return "", fmt.Errorf("sync extracted database: %w", err)
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
