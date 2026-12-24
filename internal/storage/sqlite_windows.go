package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func checkStatePath(path string) error {
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || volume[1] != ':' {
		return errors.New("SQLite requires a local Windows drive path")
	}
	root, err := windows.UTF16PtrFromString(volume + `\`)
	if err != nil {
		return err
	}
	if windows.GetDriveType(root) != windows.DRIVE_FIXED {
		return errors.New("SQLite requires a fixed local Windows drive")
	}
	return nil
}

// LockStateDir takes the exclusive writer lock on an existing state directory
// without opening the database. Close the returned file to release the lock.
// It returns ErrWriterActive immediately when the lock is already held.
func LockStateDir(directory string) (*os.File, error) {
	directory, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	if err := checkStatePath(directory); err != nil {
		return nil, err
	}
	// A local drive path can still traverse a junction or a symbolic link.
	// Require a local volume GUID for the directory that actually opened.
	dir, err := os.Open(directory)
	if err != nil {
		return nil, fmt.Errorf("open state directory: %w", err)
	}
	defer dir.Close()
	const volumeNameGUID = 1
	var finalPath [32768]uint16
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(dir.Fd()), &finalPath[0], uint32(len(finalPath)), volumeNameGUID)
	if err != nil {
		return nil, fmt.Errorf("resolve local state volume: %w", err)
	}
	if n >= uint32(len(finalPath)) {
		return nil, errors.New("local Windows state path is too long")
	}
	resolved := windows.UTF16ToString(finalPath[:n])
	if !strings.HasPrefix(resolved, `\\?\Volume{`) {
		return nil, errors.New("could not identify a local Windows volume for SQLite")
	}

	path := filepath.Join(resolved, ".writer.lock")
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, fmt.Errorf("state lock path: %w", err)
	}
	// Deny delete sharing to keep the lock name bound to the opened file.
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_ALWAYS,
		windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, fmt.Errorf("open state lock: %w", err)
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		windows.CloseHandle(handle)
		return nil, fmt.Errorf("inspect state lock: %w", err)
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		windows.CloseHandle(handle)
		return nil, errors.New("state lock is not a regular file")
	}
	err = windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &windows.Overlapped{})
	if err != nil {
		windows.CloseHandle(handle)
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, ErrWriterActive
		}
		return nil, fmt.Errorf("lock state directory: %w", err)
	}
	return os.NewFile(uintptr(handle), path), nil
}

func databaseURLPath(path string) string {
	// SQLite file URIs use forward slashes and an absolute drive path.
	return "/" + filepath.ToSlash(path)
}

var errDurableBackupUnsupported = errors.New("durable SQLite backups are unsupported on Windows")

// Backup fails before staging or publishing a snapshot until directory metadata
// can be made durable with the privileges of the Windows service account.
func (state *SQLite) Backup(context.Context, string) error {
	return errDurableBackupUnsupported
}
