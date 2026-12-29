// Package bundle validates the structure of .bnyplug packages (PLT-142/143).
// A parsed package is untrusted, including when it contains a signature.
package bundle

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"strings"
)

const (
	MaxArchiveBytes   = 32 << 20
	MaxManifestBytes  = 64 << 10
	MaxWASMBytes      = 16 << 20
	MaxSignatureBytes = 4 << 10
	maxDirectoryBytes = 64 << 10
)

// Package holds the decoded manifest and original entry bytes. Signature is
// nil when absent and otherwise contains opaque, unverified bytes.
type Package struct {
	Manifest     Manifest
	ManifestJSON []byte
	WASM         []byte
	Signature    []byte
}

var wasmHeader = []byte{0, 'a', 's', 'm', 1, 0, 0, 0}

// Read validates a named archive of the supplied size without extracting any
// files. It accepts single-disk ZIP directories with up to 64 KiB of
// metadata and 2 or 3 entries. It checks the WASM v1 header only. Module and ABI validation belong
// to the host; signature verification and install policy belong to the caller.
func Read(name string, source io.ReaderAt, size int64) (*Package, error) {
	if !strings.HasSuffix(name, ".bnyplug") {
		return nil, errors.New("plug-in archive must have a .bnyplug extension")
	}
	if size <= 0 || size > MaxArchiveBytes {
		return nil, fmt.Errorf("plug-in archive size must be between 1 and %d bytes", MaxArchiveBytes)
	}
	if source == nil {
		return nil, errors.New("plug-in archive source is required")
	}
	source = io.NewSectionReader(source, 0, size)
	if err := checkDirectory(source, size); err != nil {
		return nil, err
	}
	archive, err := zip.NewReader(source, size)
	if err != nil {
		return nil, fmt.Errorf("invalid plug-in ZIP: %w", err)
	}
	if len(archive.File) < 2 || len(archive.File) > 3 {
		return nil, errors.New("plug-in ZIP must contain 2 or 3 entries")
	}

	entries := make(map[string]*zip.File, len(archive.File))
	for _, entry := range archive.File {
		switch entry.Name {
		case "manifest.json", "plugin.wasm", "signature":
		default:
			return nil, errors.New("unexpected plug-in ZIP entry")
		}
		if entries[entry.Name] != nil {
			return nil, fmt.Errorf("duplicate %s entry", entry.Name)
		}
		if !entry.Mode().IsRegular() || entry.Flags&1 != 0 {
			return nil, fmt.Errorf("%s must be a regular, unencrypted file", entry.Name)
		}
		if entry.Method != zip.Store && entry.Method != zip.Deflate {
			return nil, fmt.Errorf("%s uses an unsupported compression method", entry.Name)
		}
		entries[entry.Name] = entry
	}
	if entries["manifest.json"] == nil || entries["plugin.wasm"] == nil {
		return nil, errors.New("plug-in ZIP requires manifest.json and plugin.wasm")
	}

	manifestJSON, err := readEntry(entries["manifest.json"], MaxManifestBytes)
	if err != nil {
		return nil, err
	}
	manifest, err := parseManifest(manifestJSON)
	if err != nil {
		return nil, fmt.Errorf("manifest.json: %w", err)
	}
	wasm, err := readEntry(entries["plugin.wasm"], MaxWASMBytes)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(wasm, wasmHeader) {
		return nil, errors.New("plugin.wasm must have a WASM v1 module header")
	}

	pkg := &Package{Manifest: manifest, ManifestJSON: manifestJSON, WASM: wasm}
	if signature := entries["signature"]; signature != nil {
		pkg.Signature, err = readEntry(signature, MaxSignatureBytes)
		if err != nil {
			return nil, err
		}
	}
	return pkg, nil
}

// Check the end record before archive/zip indexes the directory. This bounds
// both the advertised entry count and the bytes available for actual records,
// even if the archive advertises fewer entries than it contains.
func checkDirectory(source io.ReaderAt, size int64) error {
	const endBytes = 22
	const maxCommentBytes = 65535
	if size < endBytes {
		return errors.New("missing plug-in ZIP directory")
	}
	tail := make([]byte, min(size, endBytes+maxCommentBytes))
	offset := size - int64(len(tail))
	if _, err := source.ReadAt(tail, offset); err != nil {
		return fmt.Errorf("read plug-in ZIP directory: %w", err)
	}
	for i := len(tail) - endBytes; i >= 0; i-- {
		if !bytes.HasPrefix(tail[i:], []byte("PK\x05\x06")) {
			continue
		}
		end := tail[i:]
		disk := binary.LittleEndian.Uint16(end[4:6])
		directoryDisk := binary.LittleEndian.Uint16(end[6:8])
		diskEntries := binary.LittleEndian.Uint16(end[8:10])
		entries := binary.LittleEndian.Uint16(end[10:12])
		directorySize := int64(binary.LittleEndian.Uint32(end[12:16]))
		directoryOffset := int64(binary.LittleEndian.Uint32(end[16:20]))
		commentSize := int(binary.LittleEndian.Uint16(end[20:22]))
		if entries < 2 || entries > 3 || disk != 0 || directoryDisk != 0 || diskEntries != entries ||
			directorySize > maxDirectoryBytes || directoryOffset+directorySize != offset+int64(i) ||
			len(end) != endBytes+commentSize {
			return errors.New("plug-in ZIP requires a bounded single-disk directory with 2 or 3 entries")
		}
		return nil
	}
	return errors.New("missing plug-in ZIP directory")
}

func readEntry(entry *zip.File, max int64) ([]byte, error) {
	if entry.UncompressedSize64 == 0 || entry.UncompressedSize64 > uint64(max) {
		return nil, fmt.Errorf("%s size must be between 1 and %d bytes", entry.Name, max)
	}
	reader, err := entry.Open()
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", entry.Name, err)
	}
	defer reader.Close()

	data, err := io.ReadAll(io.LimitReader(reader, int64(entry.UncompressedSize64)+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", entry.Name, err)
	}
	if uint64(len(data)) != entry.UncompressedSize64 || crc32.ChecksumIEEE(data) != entry.CRC32 {
		return nil, fmt.Errorf("invalid size or checksum for %s", entry.Name)
	}
	return data, nil
}
