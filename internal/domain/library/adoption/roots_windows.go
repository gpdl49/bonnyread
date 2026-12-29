package libraryadoption

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
)

// inode is the Windows file identity: the volume serial number and the
// 128-bit file ID (FILE_ID_INFO), which is unique on ReFS as well as NTFS.
// Hard links share it; a junction or mount point has its own.
type inode struct {
	volume uint64
	id     [16]byte
}

type fileIDInfo struct {
	VolumeSerialNumber uint64
	FileID             [16]byte
}

type fileStat struct {
	inode
	attributes uint32
	sizeBytes  int64
	linkCount  uint32
	written    int64 // Last write time, 100 ns intervals since 1601.
	changed    int64 // Change time, which also moves on metadata changes.
}

type fileBasicInfo struct {
	CreationTime, LastAccessTime, LastWriteTime, ChangeTime int64
	FileAttributes                                          uint32
	_                                                       uint32
}

func handleStat(handle windows.Handle) (fileStat, error) {
	var stat fileStat
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return stat, err
	}
	stat.attributes, stat.linkCount = info.FileAttributes, info.NumberOfLinks
	stat.sizeBytes = int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow)
	var id fileIDInfo
	err := windows.GetFileInformationByHandleEx(handle, windows.FileIdInfo, (*byte)(unsafe.Pointer(&id)), uint32(unsafe.Sizeof(id)))
	if err == nil {
		stat.volume, stat.id = id.VolumeSerialNumber, id.FileID
	} else {
		// Some redirectors don't implement FileIdInfo; the 64-bit index is
		// unique there.
		stat.volume = uint64(info.VolumeSerialNumber)
		index := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
		for i := range 8 {
			stat.id[i] = byte(index >> (8 * i))
		}
	}
	var basic fileBasicInfo
	if err := windows.GetFileInformationByHandleEx(handle, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))); err != nil {
		return stat, err
	}
	stat.written, stat.changed = basic.LastWriteTime, basic.ChangeTime
	return stat, nil
}

func fstat(file *os.File) (fileStat, error) { return handleStat(windows.Handle(file.Fd())) }

func (stat fileStat) key() inode    { return stat.inode }
func (stat fileStat) size() int64   { return stat.sizeBytes }
func (stat fileStat) links() uint64 { return uint64(stat.linkCount) }
func (stat fileStat) fileKey() string {
	return fmt.Sprintf("%x:%s", stat.volume, hex.EncodeToString(stat.id[:]))
}

func (stat fileStat) stamp() string {
	return fmt.Sprintf("%x:%s:%d:%d:%d", stat.volume, hex.EncodeToString(stat.id[:]), stat.sizeBytes, stat.written, stat.changed)
}

// longPath lets CreateFile accept a path beyond MAX_PATH. Callers pass
// absolute, cleaned paths.
func longPath(path string) string {
	switch {
	case len(path) < 248 || strings.HasPrefix(path, `\\?\`):
		return path
	case strings.HasPrefix(path, `\\`):
		return `\\?\UNC\` + path[2:]
	default:
		return `\\?\` + path
	}
}

// pathKey identifies path, following a final reparse point only when follow
// is set. Only attributes are read, so a file opened elsewhere without
// sharing is still identified.
func pathKey(path string, _ fs.FileInfo, follow bool) (inode, error) {
	name, err := windows.UTF16PtrFromString(longPath(filepath.Clean(path)))
	if err != nil {
		return inode{}, err
	}
	flags := uint32(windows.FILE_FLAG_BACKUP_SEMANTICS)
	if !follow {
		flags |= windows.FILE_FLAG_OPEN_REPARSE_POINT
	}
	handle, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return inode{}, &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(handle)
	stat, err := handleStat(handle)
	return stat.inode, err
}

// rootKey identifies the directory an opened root refers to.
func rootKey(root *os.Root) (inode, error) {
	dir, err := root.Open(".")
	if err != nil {
		return inode{}, err
	}
	defer dir.Close()
	stat, err := fstat(dir)
	return stat.inode, err
}

// entryKeyer identifies walked entries relative to one pinned directory
// handle, without traversing reparse points.
type entryKeyer struct{ dir *os.File }

func entryKeys(root *os.Root) (entryKeyer, error) {
	dir, err := root.Open(".")
	return entryKeyer{dir}, err
}

func (keys entryKeyer) key(path string, _ fs.FileInfo) (inode, error) {
	if path == "." {
		stat, err := fstat(keys.dir)
		return stat.inode, err
	}
	handle, err := placement.OpenAt(windows.Handle(keys.dir.Fd()), filepath.FromSlash(path), windows.FILE_READ_ATTRIBUTES, 0)
	if err != nil {
		return inode{}, err
	}
	defer windows.CloseHandle(handle)
	stat, err := handleStat(handle)
	return stat.inode, err
}

func (keys entryKeyer) Close() error { return keys.dir.Close() }

// linkEntry reports a symlink, junction, mount point or other reparse point
// that Go reports as irregular (such as a cloud-file placeholder).
func linkEntry(entry fs.DirEntry) bool {
	return entry.Type()&(os.ModeSymlink|os.ModeIrregular) != 0
}

// unavailableAttributes mark files whose data may need a recall from offline
// or cloud storage, or that are reparse points (including deduplicated files).
const unavailableAttributes = windows.FILE_ATTRIBUTE_REPARSE_POINT | windows.FILE_ATTRIBUTE_OFFLINE |
	windows.FILE_ATTRIBUTE_RECALL_ON_OPEN | windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS

// openRegular opens one component relative to the pinned directory without
// following reparse points. The file must have exactly one link, must not
// be blocked and must be the entry that Lstat described.
func openRegular(root *os.Root, name string, blocked map[inode]bool) (*os.File, fileStat, error) {
	var stat fileStat
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return nil, stat, errors.New("path is not a regular file")
	}
	dir, err := root.Open(".")
	if err != nil {
		return nil, stat, err
	}
	defer dir.Close()
	handle, err := placement.OpenAt(windows.Handle(dir.Fd()), name, windows.FILE_GENERIC_READ, windows.FILE_NON_DIRECTORY_FILE)
	if err != nil {
		return nil, stat, err
	}
	file := os.NewFile(uintptr(handle), name)
	kind, err := windows.GetFileType(handle)
	if err == nil {
		stat, err = handleStat(handle)
	}
	switch {
	case err != nil:
	case kind != windows.FILE_TYPE_DISK || stat.attributes&unavailableAttributes != 0:
		err = errors.New("path is not a regular local file")
	case blocked[stat.inode] || stat.linkCount != 1:
		err = errAlias
	}
	if err == nil {
		var after fs.FileInfo
		after, err = file.Stat()
		if err == nil && !os.SameFile(before, after) {
			err = errors.New("file changed during open")
		}
	}
	if err != nil {
		file.Close()
		return nil, stat, err
	}
	return file, stat, nil
}
