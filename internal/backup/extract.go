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
	// maxArchiveMembers is the number of tar entries a physical archive holds.
	maxArchiveMembers = 2
	// maxTrailingBytes bounds tar padding after the end-of-archive marker.
	maxTrailingBytes = 1 << 20
	// maxDecoderWindow bounds zstd decoder memory; Bonnyread's encoder uses far less.
	maxDecoderWindow = 64 << 20
)

var (
	// ErrEncryptedArchive means the archive is age ciphertext or flags itself as encrypted.
	ErrEncryptedArchive = errors.New("encrypted backup archives are not supported yet")
	// ErrArchiveLimit means a member or the archive exceeds a configured bound.
	ErrArchiveLimit = errors.New("backup archive exceeds a size or entry limit")
	// ErrUnsafeMember means a tar entry has an unexpected name or type.
	ErrUnsafeMember = errors.New("backup archive contains an unsafe or unexpected member")
)

var ageHeader = []byte("age-encryption.org/")

type extractLimits struct {
	maxDatabase int64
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
	head := make([]byte, len(ageHeader))
	if n, _ := io.ReadFull(file, head); bytes.Equal(head[:n], ageHeader) {
		return extracted{}, fmt.Errorf("%w: %s is age ciphertext", ErrEncryptedArchive, archivePath)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return extracted{}, err
	}

	decoder, err := zstd.NewReader(file, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(maxDecoderWindow))
	if err != nil {
		return extracted{}, fmt.Errorf("%w: %v", ErrCorruptArchive, err)
	}
	defer decoder.Close()
	stream := &contextReader{ctx: ctx, reader: decoder}
	tarReader := tar.NewReader(stream)

	var (
		result      extracted
		gotManifest bool
		gotDatabase bool
		members     int
	)
	for {
		if err := ctx.Err(); err != nil {
			return extracted{}, err
		}
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return extracted{}, fmt.Errorf("%w: %v", ErrCorruptArchive, err)
		}
		members++
		if members > maxArchiveMembers {
			return extracted{}, fmt.Errorf("%w: more than %d entries", ErrArchiveLimit, maxArchiveMembers)
		}
		if header.Typeflag != tar.TypeReg || header.Linkname != "" {
			return extracted{}, fmt.Errorf("%w: %q has tar type %q", ErrUnsafeMember, header.Name, header.Typeflag)
		}
		switch header.Name {
		case ManifestName:
			if gotManifest {
				return extracted{}, fmt.Errorf("%w: duplicate %s", ErrUnsafeMember, ManifestName)
			}
			if header.Size < 0 || header.Size > MaxManifestBytes {
				return extracted{}, fmt.Errorf("%w: %s is %d bytes (limit %d)", ErrArchiveLimit, ManifestName, header.Size, MaxManifestBytes)
			}
			raw, err := io.ReadAll(tarReader)
			if err != nil {
				return extracted{}, fmt.Errorf("%w: %v", ErrCorruptArchive, err)
			}
			manifest, err := decodeManifest(raw)
			if err != nil {
				return extracted{}, err
			}
			if manifest.Encrypted {
				return extracted{}, fmt.Errorf("%w: manifest is flagged encrypted", ErrEncryptedArchive)
			}
			if err := manifest.validate("", DialectSQLite); err != nil {
				return extracted{}, err
			}
			result.manifest = manifest
			gotManifest = true
		case ArchiveDatabaseName:
			if !gotManifest {
				return extracted{}, fmt.Errorf("%w: %s precedes %s", ErrUnsafeMember, ArchiveDatabaseName, ManifestName)
			}
			if gotDatabase {
				return extracted{}, fmt.Errorf("%w: duplicate %s", ErrUnsafeMember, ArchiveDatabaseName)
			}
			if header.Size < 0 || header.Size > limits.maxDatabase {
				return extracted{}, fmt.Errorf("%w: %s is %d bytes (limit %d)", ErrArchiveLimit, ArchiveDatabaseName, header.Size, limits.maxDatabase)
			}
			result.dbPath = filepath.Join(directory, ArchiveDatabaseName)
			result.sha256, err = writeMember(result.dbPath, tarReader, header.Size)
			if err != nil {
				return extracted{}, err
			}
			result.size = header.Size
			gotDatabase = true
		default:
			return extracted{}, fmt.Errorf("%w: %q", ErrUnsafeMember, header.Name)
		}
	}
	if !gotManifest || !gotDatabase {
		return extracted{}, fmt.Errorf("%w: incomplete archive", ErrCorruptArchive)
	}
	// Drain the stream so a truncated final zstd block or a missing frame
	// checksum is detected, and refuse data hidden after the tar trailer.
	trailing, err := io.ReadAll(io.LimitReader(stream, maxTrailingBytes+1))
	if err != nil {
		return extracted{}, fmt.Errorf("%w: %v", ErrCorruptArchive, err)
	}
	if len(trailing) > maxTrailingBytes || bytes.ContainsFunc(trailing, func(r rune) bool { return r != 0 }) {
		return extracted{}, fmt.Errorf("%w: data after tar end-of-archive", ErrUnsafeMember)
	}
	return result, nil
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
