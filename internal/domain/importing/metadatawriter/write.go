package metadatawriter

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
)

// Outcome says what Write did.
type Outcome int

const (
	// Written means the sidecar was created or replaced.
	Written Outcome = iota + 1
	// Unchanged means the file already has the content.
	Unchanged
	// Unmanaged means a file we may not overwrite holds the path.
	Unmanaged
)

// maxSidecar bounds what is read of an existing file. Ours are far smaller.
const maxSidecar = 1 << 20

// Write puts extra in the library opened as root. owned is the hash of the
// content a writer last wrote there, or nil. An existing file is replaced
// only while its content still has that hash, so a file that someone else
// made or edited is left alone (IMP-074). The new content is written and
// synced under a temporary name in the same directory and renamed into place.
// The sidecar's directory must exist and be reached through real directories.
func Write(root *os.Root, extra ExtraSpec, owned []byte) (Outcome, error) {
	rel := filepath.FromSlash(extra.RelPath)
	if !filepath.IsLocal(rel) || path.Clean(extra.RelPath) != extra.RelPath || extra.RelPath == "." {
		return 0, errors.New("invalid sidecar path")
	}
	dir, err := openRealDirectory(root, filepath.Dir(rel))
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	name := filepath.Base(rel)
	info, err := dir.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return 0, err
	case !info.Mode().IsRegular() || info.Size() > maxSidecar:
		return Unmanaged, nil
	default:
		current, err := hashFile(dir, name)
		if err != nil {
			return 0, err
		}
		if bytes.Equal(current, extra.Hash) {
			return Unchanged, nil
		}
		if !bytes.Equal(current, owned) {
			return Unmanaged, nil
		}
	}
	content, err := extra.Content()
	if err != nil {
		return 0, err
	}
	// Hidden, so a scan never lists a temporary file left by a crash.
	temporary := ".bonnyread-sidecar-" + uuid.NewString() + ".tmp"
	file, err := dir.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, err
	}
	_, writeErr := io.Copy(file, content)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return 0, errors.Join(err, dir.Remove(temporary))
	}
	if err := dir.Rename(temporary, name); err != nil {
		return 0, errors.Join(err, dir.Remove(temporary))
	}
	return Written, placement.SyncDirectory(dir)
}

func openRealDirectory(root *os.Root, rel string) (*os.Root, error) {
	if rel != "." {
		prefix := ""
		for _, part := range strings.Split(rel, string(os.PathSeparator)) {
			prefix = filepath.Join(prefix, part)
			info, err := root.Lstat(prefix)
			if err != nil {
				return nil, err
			}
			if !info.IsDir() {
				return nil, errors.New("sidecar directory is not a real directory")
			}
		}
	}
	return root.OpenRoot(rel)
}

func hashFile(dir *os.Root, name string) ([]byte, error) {
	file, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, io.LimitReader(file, maxSidecar+1)); err != nil {
		return nil, err
	}
	return hash.Sum(nil), nil
}
