package extract

import (
	"archive/zip"
	"errors"
	"os"
	"strings"

	"github.com/bodgit/sevenzip"
	"github.com/nwaples/rardecode/v2"
)

// UncompressedSize returns the DLD-071 space need: the uncompressed size
// from RAR, 7z or zip headers, or the archive size × 1.1 when the headers
// give none (other formats, unknown sizes or encrypted headers).
func UncompressedSize(archives []string, passwords []string) (uint64, error) {
	var total uint64
	for _, archive := range archives {
		size, ok := headerSize(archive, passwords)
		if !ok {
			info, err := os.Stat(archive)
			if err != nil {
				return 0, wrap(ReasonIO, err)
			}
			size = uint64(info.Size()) + uint64(info.Size())/10
		}
		total += size
	}
	return total, nil
}

func headerSize(archive string, passwords []string) (uint64, bool) {
	name := strings.ToLower(archive)
	switch {
	case strings.HasSuffix(name, ".zip"):
		reader, err := zip.OpenReader(archive)
		if err != nil {
			return 0, false
		}
		defer reader.Close()
		var total uint64
		for _, file := range reader.File {
			total += file.UncompressedSize64
		}
		return total, true
	case strings.HasSuffix(name, ".rar"):
		for _, password := range append([]string{""}, passwords...) {
			files, err := rardecode.List(archive, rardecode.Password(password))
			if errors.Is(err, rardecode.ErrArchiveEncrypted) || errors.Is(err, rardecode.ErrBadPassword) {
				continue
			}
			if err != nil {
				return 0, false
			}
			var total uint64
			for _, file := range files {
				if file.UnKnownSize || file.UnPackedSize < 0 {
					return 0, false
				}
				total += uint64(file.UnPackedSize)
			}
			return total, true
		}
	case strings.HasSuffix(name, ".7z") || strings.HasSuffix(name, ".7z.001"):
		for _, password := range append([]string{""}, passwords...) {
			reader, err := sevenzip.OpenReaderWithPassword(archive, password)
			if err != nil {
				continue
			}
			var total uint64
			for _, file := range reader.File {
				total += file.UncompressedSize
			}
			_ = reader.Close()
			return total, true
		}
	}
	return 0, false
}
