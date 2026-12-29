package plugins

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"strings"

	"github.com/bodgit/sevenzip"
	"github.com/nwaples/rardecode/v2"
)

// maxArchiveDictionary bounds the decompression window an archive may ask the
// host to allocate. Archivers shrink the window to the content size, so real
// subtitle and release archives stay far below it.
const maxArchiveDictionary = 64 << 20

var errArchiveEncrypted = errors.New("archive is encrypted or password-protected")

type archiveRequest struct {
	Data []byte `json:"data"`
	Name string `json:"name"`
	// Format is "zip", "rar" or "7z"; empty detects it from the magic bytes.
	Format string `json:"format"`
}

type archiveEntry struct {
	Name string `json:"name"`
	Size uint64 `json:"size"`
	Dir  bool   `json:"dir"`
}

// archive is one opened archive whose directory is within the limits. Entry
// names are returned as stored: they are never used as host paths.
type archive interface {
	entries() []archiveEntry
	// open streams the first file entry with this name.
	open(name string) (io.ReadCloser, error)
}

// archiveIndex collects an archive's directory and enforces the entry count and
// total declared size the same way for every format.
type archiveIndex struct {
	maxBytes   int64
	maxEntries int
	total      uint64
	list       []archiveEntry
}

func (x *archiveIndex) entries() []archiveEntry { return x.list }

func (x *archiveIndex) add(entry archiveEntry) error {
	if len(x.list) >= x.maxEntries {
		return tooManyEntries(x.maxEntries)
	}
	// Compare against the remainder so that huge declared sizes cannot wrap.
	if entry.Size > uint64(x.maxBytes)-x.total {
		return fmt.Errorf("archive expands beyond %d bytes", x.maxBytes)
	}
	x.total += entry.Size
	x.list = append(x.list, entry)
	return nil
}

// find returns the position of the first file entry called name.
func (x *archiveIndex) find(name string) (int, error) {
	for i, entry := range x.list {
		if entry.Name == name && !entry.Dir {
			return i, nil
		}
	}
	return 0, fmt.Errorf("entry %q not found", name)
}

func tooManyEntries(limit int) error {
	return fmt.Errorf("archive has more than %d entries", limit)
}

func archiveFormat(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte("PK\x03\x04")), bytes.HasPrefix(data, []byte("PK\x05\x06")):
		return "zip"
	case bytes.HasPrefix(data, []byte("Rar!\x1a\x07")):
		return "rar"
	case bytes.HasPrefix(data, []byte("7z\xbc\xaf\x27\x1c")):
		return "7z"
	}
	return ""
}

func (e *hostEnv) openArchive(data []byte, format string) (archive, error) {
	detected := archiveFormat(data)
	if format == "" {
		format = detected
	}
	if format != "zip" && format != "rar" && format != "7z" {
		return nil, errors.New("unsupported archive format: only zip, rar and 7z are supported")
	}
	if format != detected {
		return nil, fmt.Errorf("invalid %s: wrong signature", format)
	}
	maxBytes, maxEntries := e.archiveLimits()
	index := archiveIndex{maxBytes: maxBytes, maxEntries: maxEntries}
	switch format {
	case "rar":
		return openRAR(data, index)
	case "7z":
		return openSevenZip(data, index)
	}
	return openZip(data, index)
}

func (e *hostEnv) archiveLimits() (int64, int) {
	maxBytes, maxEntries := e.Archives.MaxBytes, e.Archives.MaxEntries
	if maxBytes <= 0 {
		maxBytes = defaultArchiveMax
	}
	if maxEntries <= 0 {
		maxEntries = defaultArchiveN
	}
	return maxBytes, maxEntries
}

type zipArchive struct {
	archiveIndex
	r *zip.Reader
}

func openZip(data []byte, index archiveIndex) (archive, error) {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("invalid zip: %w", err)
	}
	a := &zipArchive{archiveIndex: index, r: r}
	for _, f := range r.File {
		if f.Flags&1 != 0 {
			return nil, errArchiveEncrypted
		}
		if err := a.add(archiveEntry{Name: f.Name, Size: f.UncompressedSize64, Dir: f.FileInfo().IsDir()}); err != nil {
			return nil, err
		}
	}
	return a, nil
}

func (a *zipArchive) open(name string) (io.ReadCloser, error) {
	i, err := a.find(name)
	if err != nil {
		return nil, err
	}
	return a.r.File[i].Open()
}

type rarArchive struct {
	archiveIndex
	data []byte
}

func rarReader(data []byte) (*rardecode.Reader, error) {
	return rardecode.NewReader(bytes.NewReader(data), rardecode.MaxDictionarySize(maxArchiveDictionary))
}

func rarError(err error) error {
	if errors.Is(err, rardecode.ErrArchiveEncrypted) || errors.Is(err, rardecode.ErrArchivedFileEncrypted) {
		return errArchiveEncrypted
	}
	return fmt.Errorf("invalid rar: %w", err)
}

// openRAR walks the whole archive: RAR has no central directory. Each entry is
// checked against the limits before the reader moves past it, which bounds the
// decompression that skipping a solid entry costs.
func openRAR(data []byte, index archiveIndex) (archive, error) {
	r, err := rarReader(data)
	if err != nil {
		return nil, rarError(err)
	}
	a := &rarArchive{archiveIndex: index, data: data}
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return a, nil
		}
		if err != nil {
			return nil, rarError(err)
		}
		if h.Encrypted || h.HeaderEncrypted {
			return nil, errArchiveEncrypted
		}
		if h.UnKnownSize || h.UnPackedSize < 0 {
			return nil, errors.New("invalid rar: entry size is not declared")
		}
		entry := archiveEntry{Name: h.Name, Size: uint64(h.UnPackedSize), Dir: h.IsDir}
		if h.IsDir && !strings.HasSuffix(entry.Name, "/") {
			entry.Name += "/" // as zip and 7z name directories
		}
		if err := a.add(entry); err != nil {
			return nil, err
		}
	}
}

func (a *rarArchive) open(name string) (io.ReadCloser, error) {
	i, err := a.find(name)
	if err != nil {
		return nil, err
	}
	r, err := rarReader(a.data)
	if err != nil {
		return nil, rarError(err)
	}
	for range i + 1 {
		if _, err := r.Next(); err != nil {
			return nil, rarError(err)
		}
	}
	return io.NopCloser(r), nil
}

type sevenZipArchive struct {
	archiveIndex
	r *sevenzip.Reader
}

func openSevenZip(data []byte, index archiveIndex) (archive, error) {
	// The library trusts header counts and coder properties when it allocates.
	if err := checkSevenZipHeader(data, index.maxEntries); err != nil {
		return nil, err
	}
	r, err := sevenzip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("invalid 7z: %w", err)
	}
	a := &sevenZipArchive{archiveIndex: index, r: r}
	for _, f := range r.File {
		if err := a.add(archiveEntry{Name: f.Name, Size: f.UncompressedSize, Dir: f.FileInfo().IsDir()}); err != nil {
			return nil, err
		}
	}
	return a, nil
}

func (a *sevenZipArchive) open(name string) (io.ReadCloser, error) {
	i, err := a.find(name)
	if err != nil {
		return nil, err
	}
	return a.r.File[i].Open()
}

// readArchiveEntry reads one member. The declared size can lie, so the actual
// stream is bounded too and must match it.
func readArchiveEntry(a archive, format, name string, maxBytes int64) ([]byte, error) {
	rc, err := a.open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(io.LimitReader(rc, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read entry: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("entry expands beyond %d bytes", maxBytes)
	}
	// archive/zip and rardecode verify their checksums; sevenzip does not.
	if s, ok := a.(*sevenZipArchive); ok {
		i, _ := s.find(name)
		f := s.r.File[i]
		if uint64(len(data)) != f.UncompressedSize || (f.CRC32 != 0 && crc32.ChecksumIEEE(data) != f.CRC32) {
			return nil, fmt.Errorf("read entry: invalid %s: size or checksum mismatch", format)
		}
	}
	return data, nil
}

// recoverArchive turns a parser panic on malformed input into an error.
func recoverArchive(err *error) {
	if recover() != nil {
		*err = errors.New("invalid archive: parser panicked")
	}
}

func callArchiveList(_ context.Context, e *hostEnv, request []byte) (_ any, err error) {
	req, err := e.decodeArchive(request)
	if err != nil {
		return nil, err
	}
	defer recoverArchive(&err)
	a, err := e.openArchive(req.Data, req.Format)
	if err != nil {
		return nil, err
	}
	// An empty archive lists as [], not null.
	return map[string]any{"entries": append([]archiveEntry{}, a.entries()...)}, nil
}

func callArchiveRead(_ context.Context, e *hostEnv, request []byte) (_ any, err error) {
	req, err := e.decodeArchive(request)
	if err != nil {
		return nil, err
	}
	defer recoverArchive(&err)
	a, err := e.openArchive(req.Data, req.Format)
	if err != nil {
		return nil, err
	}
	maxBytes, _ := e.archiveLimits()
	data, err := readArchiveEntry(a, archiveFormat(req.Data), req.Name, maxBytes)
	if err != nil {
		return nil, err
	}
	return map[string][]byte{"data": data}, nil
}

func (e *hostEnv) decodeArchive(request []byte) (archiveRequest, error) {
	var req archiveRequest
	if !e.caps().Archives {
		return req, notGranted("archive", "capability archives")
	}
	err := decode(request, &req)
	return req, err
}
