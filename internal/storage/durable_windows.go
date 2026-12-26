package storage

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// SyncDir flushes a directory's metadata. NTFS and ReFS accept
// FlushFileBuffers on a directory handle opened for writing, which needs only
// the rights the service account already has on its own data directory (no
// volume handle or administrator rights).
func SyncDir(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(handle)
	if err := windows.FlushFileBuffers(handle); err != nil {
		return fmt.Errorf("sync %s: %w", path, err)
	}
	return nil
}

// Publish makes a closed, synced staging file visible as destination in the
// same directory without replacing an existing file (os.ErrExist), then makes
// the new entry durable. MoveFileEx without MOVEFILE_REPLACE_EXISTING fails
// when destination exists, and MOVEFILE_WRITE_THROUGH returns only after the
// rename reached the disk. The staging name is consumed on success.
func Publish(staging, destination string) error {
	from, err := windows.UTF16PtrFromString(staging)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return &os.LinkError{Op: "publish", Old: staging, New: destination, Err: err}
	}
	return SyncDir(filepath.Dir(destination))
}
