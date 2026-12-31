package placement

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func checkPlacementWrites() error { return nil }

// OpenAt opens name relative to the directory handle dir with the native API,
// so the path length is not limited by MAX_PATH. OBJ_DONT_REPARSE refuses to
// traverse a reparse point (symlink, junction or mount point) in any
// component, and FILE_OPEN_REPARSE_POINT opens a final reparse point itself
// rather than its target. An empty name reopens dir with the new access.
func OpenAt(dir windows.Handle, name string, access, options uint32) (windows.Handle, error) {
	objectName, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return 0, err
	}
	attributes := windows.OBJECT_ATTRIBUTES{
		RootDirectory: dir,
		ObjectName:    objectName,
		Attributes:    windows.OBJ_CASE_INSENSITIVE | windows.OBJ_DONT_REPARSE,
	}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	var status windows.IO_STATUS_BLOCK
	var handle windows.Handle
	err = windows.NtCreateFile(&handle, access|windows.SYNCHRONIZE, &attributes, &status, nil, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN,
		options|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return 0, &os.PathError{Op: "open", Path: name, Err: ntError(err)}
	}
	return handle, nil
}

// ntError converts an NTSTATUS so errors.Is works with fs and Win32 errors.
func ntError(err error) error {
	var status windows.NTStatus
	if errors.As(err, &status) {
		return status.Errno()
	}
	return err
}

// withDirectory runs fn with the handle of the directory root refers to.
func withDirectory(root *os.Root, fn func(windows.Handle) error) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return fn(windows.Handle(dir.Fd()))
}

// syncDirectory flushes the directory's metadata. NTFS and ReFS accept
// FlushFileBuffers on a directory handle opened for writing; the rooted
// handle is reopened in place rather than by path.
func syncDirectory(root *os.Root) error {
	return withDirectory(root, func(dir windows.Handle) error {
		handle, err := OpenAt(dir, "", windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_DIRECTORY_FILE)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(handle)
		// The SMB redirector has no directory flush and answers
		// ERROR_INVALID_FUNCTION; the server has already applied the
		// create, link or delete when the request completes.
		if err := windows.FlushFileBuffers(handle); err != nil && !errors.Is(err, windows.ERROR_INVALID_FUNCTION) {
			return &os.PathError{Op: "sync", Path: root.Name(), Err: err}
		}
		return nil
	})
}

// Directory access rights and the GetFinalPathNameByHandle flag that
// x/sys/windows does not define.
const (
	fileAddFile         = 0x2
	fileAddSubdirectory = 0x4
	volumeNameDOS       = 0x0
)

// fileLinkInformation is FILE_INFORMATION_CLASS FileLinkInformation (11);
// x/sys/windows names the FileLinkInformationEx value (72) instead.
const fileLinkInformation = 11

type fileLinkInfo struct {
	ReplaceIfExists byte
	RootDirectory   windows.Handle
	FileNameLength  uint32
	FileName        [windows.MAX_LONG_PATH]uint16
}

// stageHardlink creates stage in target as a new name for name in source,
// both resolved relative to the pinned directory handles. The link never
// replaces an existing entry. It reports false where the volume or share
// cannot link the file, so the caller copies instead.
func stageHardlink(source, target *os.Root, name, stage string) (bool, error) {
	if !component(name) || !component(stage) {
		return false, errors.New("invalid hardlink name")
	}
	var linked bool
	err := withDirectory(source, func(from windows.Handle) error {
		return withDirectory(target, func(to windows.Handle) error {
			handle, err := OpenAt(from, name, windows.FILE_WRITE_ATTRIBUTES, windows.FILE_NON_DIRECTORY_FILE)
			if err != nil {
				return err
			}
			defer windows.CloseHandle(handle)
			info := fileLinkInfo{RootDirectory: to}
			wide, err := windows.UTF16FromString(stage)
			if err != nil {
				return err
			}
			if len(wide) > len(info.FileName) {
				return windows.ERROR_FILENAME_EXCED_RANGE
			}
			copy(info.FileName[:], wide)
			info.FileNameLength = uint32((len(wide) - 1) * 2)
			var status windows.IO_STATUS_BLOCK
			err = windows.NtSetInformationFile(handle, &status, (*byte)(unsafe.Pointer(&info)),
				uint32(unsafe.Sizeof(info)), fileLinkInformation)
			switch {
			case err == nil:
				linked = true
				return nil
			case errors.Is(err, windows.STATUS_NOT_SAME_DEVICE), errors.Is(err, windows.STATUS_NOT_SUPPORTED),
				errors.Is(err, windows.STATUS_INVALID_DEVICE_REQUEST), errors.Is(err, windows.STATUS_TOO_MANY_LINKS),
				errors.Is(err, windows.STATUS_ACCESS_DENIED):
				return nil
			case errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION):
				return &os.LinkError{Op: "link", Old: name, New: stage, Err: fs.ErrExist}
			default:
				return &os.LinkError{Op: "link", Old: name, New: stage, Err: ntError(err)}
			}
		})
	})
	return linked, err
}

// openRegularFile opens a file below root. A nested name is resolved one
// directory at a time, because OpenAt takes a single component.
func openRegularFile(root *os.Root, name string) (*os.File, error) {
	if dir := filepath.Dir(name); dir != "." && safeRelative(name) {
		parent, err := openDirectory(root, dir, false)
		if err != nil {
			return nil, err
		}
		defer parent.Close()
		return openRegularFile(parent, filepath.Base(name))
	}
	if !component(name) || strings.TrimRight(name, ". ") != name {
		return nil, errors.New("invalid media filename")
	}
	var file *os.File
	err := withDirectory(root, func(dir windows.Handle) error {
		// Open a single component relative to the pinned directory, without
		// traversing a reparse point even if the entry changed after Lstat.
		handle, err := OpenAt(dir, name, windows.FILE_GENERIC_READ, windows.FILE_NON_DIRECTORY_FILE)
		if err != nil {
			return err
		}
		var info windows.ByHandleFileInformation
		kind, kindErr := windows.GetFileType(handle)
		infoErr := windows.GetFileInformationByHandle(handle, &info)
		if err := errors.Join(kindErr, infoErr); err != nil {
			windows.CloseHandle(handle)
			return err
		}
		if kind != windows.FILE_TYPE_DISK || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			windows.CloseHandle(handle)
			return errors.New("media file is not a regular disk file")
		}
		file = os.NewFile(uintptr(handle), name)
		return nil
	})
	return file, err
}

// fileBasicInfo is FILE_BASIC_INFO; times are 100 ns intervals since 1601.
type fileBasicInfo struct {
	CreationTime, LastAccessTime, LastWriteTime, ChangeTime int64
	FileAttributes                                          uint32
	_                                                       uint32
}

// FileTimes returns the last write and change times of an open file. NTFS
// and ReFS update ChangeTime on any data or metadata change, like st_ctime.
func FileTimes(handle windows.Handle) (written, changed time.Time, err error) {
	var info fileBasicInfo
	err = windows.GetFileInformationByHandleEx(handle, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return filetime(info.LastWriteTime), filetime(info.ChangeTime), nil
}

func filetime(value int64) time.Time {
	return time.Unix(0, (value-116444736000000000)*100)
}

// Use change time as well as size and modification time so replay detects a
// write between verification and publication even if the mtime was restored.
func packChangeTime(file *os.File) (time.Time, error) {
	_, changed, err := FileTimes(windows.Handle(file.Fd()))
	return changed, err
}

// CanonicalLibraryPath accepts one spelling per directory: an absolute,
// cleaned drive-letter or UNC path below the volume (a UNC share itself is
// allowed), without \\?\ or \\.\ device prefixes, alternate data streams,
// reserved device names, or components ending in a dot or space, which
// Win32 would silently strip.
func CanonicalLibraryPath(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path ||
		strings.HasPrefix(path, `\\?\`) || strings.HasPrefix(path, `\\.\`) || strings.ContainsRune(path, '/') {
		return false
	}
	volume := filepath.VolumeName(path)
	rest := path[len(volume):]
	if rest == "" {
		return strings.HasPrefix(volume, `\\`)
	}
	if !strings.HasPrefix(rest, `\`) || rest == `\` {
		return false
	}
	for _, part := range strings.Split(rest[1:], `\`) {
		if !filepath.IsLocal(part) || strings.ContainsRune(part, ':') || strings.TrimRight(part, ". ") != part {
			return false
		}
	}
	return true
}

// RealDirectoryPath rejects a canonical path when the directory or any
// ancestor below the volume is a reparse point. filepath.EvalSymlinks does
// not resolve junctions or mount points, so this is checked separately.
func RealDirectoryPath(path string) error {
	volume := filepath.VolumeName(path)
	current := volume
	for _, part := range strings.Split(strings.TrimPrefix(path[len(volume):], `\`), `\`) {
		if part == "" {
			continue
		}
		current += `\` + part
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		data, ok := info.Sys().(*syscall.Win32FileAttributeData)
		if !ok || data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || !info.IsDir() {
			return errors.New("library path contains a reparse point or a non-directory")
		}
	}
	return nil
}

// DirectoryWritable checks that the process may add entries to the
// directory and that its volume is not read-only.
func DirectoryWritable(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	handle, err := OpenAt(windows.Handle(dir.Fd()), "", fileAddFile|fileAddSubdirectory, windows.FILE_DIRECTORY_FILE)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	var flags uint32
	if err := windows.GetVolumeInformationByHandle(handle, nil, 0, nil, nil, &flags, nil, 0); err != nil {
		return err
	}
	if flags&windows.FILE_READ_ONLY_VOLUME != 0 {
		return &os.PathError{Op: "check write", Path: path, Err: windows.ERROR_WRITE_PROTECT}
	}
	return nil
}

// AvailableBytes reports the space available to this account (quota aware)
// on the volume of an opened directory, resolved from its handle.
func AvailableBytes(root *os.Root) (*int64, error) {
	var free *int64
	err := withDirectory(root, func(dir windows.Handle) error {
		buffer := make([]uint16, windows.MAX_LONG_PATH)
		n, err := windows.GetFinalPathNameByHandle(dir, &buffer[0], uint32(len(buffer)), volumeNameDOS)
		if err != nil {
			return err
		}
		if int(n) >= len(buffer) {
			return windows.ERROR_INSUFFICIENT_BUFFER
		}
		name := windows.UTF16ToString(buffer[:n])
		if !strings.HasSuffix(name, `\`) {
			name += `\`
		}
		wide, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return err
		}
		var available, total, totalFree uint64
		if err := windows.GetDiskFreeSpaceEx(wide, &available, &total, &totalFree); err != nil {
			return err
		}
		value := int64(min(available, uint64(1<<63-1)))
		free = &value
		return nil
	})
	return free, err
}

// fileKey is empty: os.FileInfo carries no file ID on Windows, as in
// libraryscan.
func fileKey(os.FileInfo) string { return "" }

func tryMutationLock(*os.File) (acquired, supported bool, err error) {
	return false, false, nil
}

func handleFileKey(file *os.File) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x:%x", info.VolumeSerialNumber, uint64(info.FileIndexHigh)<<32|uint64(info.FileIndexLow)), nil
}
