package placement

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

// The Retire step of an upgrade (06-import.md IMP-044, IMP-045). A replaced
// file is first renamed beside itself to a hidden, deterministic name; the
// library scan skips hidden names, and a replay finds the file again from
// the journal alone. Clean later moves the retired file to the recycle bin
// or deletes it, always after Record.

// RetiredName is the root-relative name of rel while it is retired.
func RetiredName(rel, opID string) string {
	dir, base := filepath.Split(rel)
	return filepath.Join(dir, "."+base+".br-"+opID+".retired")
}

// ErrRetiredMissing means neither the file nor its retired name exists.
var ErrRetiredMissing = errors.New("the replaced file is gone")

// Retire renames rootPath/rel to RetiredName(rel, opID). It is idempotent:
// a file that is already retired is left as it is.
func Retire(rootPath string, marker uuid.UUID, rel, opID string) error {
	return renameRetired(rootPath, marker, rel, opID, true)
}

// Unretire restores a retired file to rel, compensating a placement that
// failed after its Retire step (IMP-047). A file that is not retired, or
// whose original name is taken again, is left as it is.
func Unretire(rootPath string, marker uuid.UUID, rel, opID string) error {
	return renameRetired(rootPath, marker, rel, opID, false)
}

// DeleteRetired removes a retired file in Clean when the root has no
// recycle bin. A file already gone is cleaned.
func DeleteRetired(rootPath string, marker uuid.UUID, rel, opID string) error {
	dir, _, retired, err := openRetired(rootPath, marker, rel, opID)
	if err != nil {
		return err
	}
	defer dir.Close()
	info, err := dir.Lstat(retired)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("the retired entry is not a regular file")
	}
	if err := dir.Remove(retired); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncDirectory(dir)
}

func openRetired(rootPath string, marker uuid.UUID, rel, opID string) (*os.Root, string, string, error) {
	if !effectID(opID) || !safeRelative(rel) {
		return nil, "", "", errors.New("invalid retire entry")
	}
	library, err := OpenLibrary(rootPath)
	if err != nil {
		return nil, "", "", err
	}
	defer library.Close()
	if err := VerifyMarker(library, marker); err != nil {
		return nil, "", "", err
	}
	dir, err := openDirectory(library, filepath.Dir(rel), false)
	if err != nil {
		return nil, "", "", err
	}
	return dir, filepath.Base(rel), filepath.Base(RetiredName(rel, opID)), nil
}

func renameRetired(rootPath string, marker uuid.UUID, rel, opID string, retire bool) error {
	dir, name, retired, err := openRetired(rootPath, marker, rel, opID)
	if errors.Is(err, fs.ErrNotExist) && !retire {
		return nil // the directory is gone, so nothing was retired there
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	from, to := name, retired
	if !retire {
		from, to = retired, name
	}
	src, err := dir.Lstat(from)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if _, err := dir.Lstat(to); err == nil {
			return nil // already done
		}
		if retire {
			return ErrRetiredMissing
		}
		return nil
	case err != nil:
		return err
	case !src.Mode().IsRegular():
		return errors.New("the retired entry is not a regular file")
	}
	if err := dir.Link(from, to); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	dst, err := dir.Lstat(to)
	if err != nil {
		return err
	}
	if !os.SameFile(src, dst) {
		if retire {
			return errors.Join(ErrConflict, errors.New("the retired name is taken"))
		}
		return nil // the original name is taken again; keep the retired copy
	}
	if err := syncDirectory(dir); err != nil {
		return err
	}
	current, err := dir.Lstat(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(src, current) {
		return ErrConflict
	}
	if err := dir.Remove(from); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncDirectory(dir)
}
