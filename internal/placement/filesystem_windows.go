package placement

import (
	"errors"
	"os"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Directory metadata durability is required for both marker creation and
// journal publication. Refuse writes before creating any filesystem entries.
func checkPlacementWrites() error { return ErrDurablePlacementUnsupported }

func syncDirectory(*os.Root) error { return ErrDurablePlacementUnsupported }

func stageHardlink(*os.Root, *os.Root, string, string) (bool, error) {
	return false, ErrDurablePlacementUnsupported
}

func openRegularFile(root *os.Root, name string) (*os.File, error) {
	if !component(name) || strings.TrimRight(name, ". ") != name {
		return nil, errors.New("invalid media filename")
	}
	directory, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer directory.Close()

	objectName, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return nil, err
	}
	attributes := windows.OBJECT_ATTRIBUTES{
		RootDirectory: windows.Handle(directory.Fd()),
		ObjectName:    objectName,
		Attributes:    windows.OBJ_CASE_INSENSITIVE | windows.OBJ_DONT_REPARSE,
	}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	var status windows.IO_STATUS_BLOCK
	var handle windows.Handle
	// Open a single component relative to the pinned directory, without
	// traversing a reparse point even if the entry changed after Lstat.
	err = windows.NtCreateFile(&handle, windows.FILE_GENERIC_READ, &attributes, &status,
		nil, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN,
		windows.FILE_NON_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open media file", Path: name, Err: err}
	}

	var info windows.ByHandleFileInformation
	kind, kindErr := windows.GetFileType(handle)
	infoErr := windows.GetFileInformationByHandle(handle, &info)
	if err := errors.Join(kindErr, infoErr); err != nil {
		windows.CloseHandle(handle)
		return nil, err
	}
	if kind != windows.FILE_TYPE_DISK || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		windows.CloseHandle(handle)
		return nil, errors.New("media file is not a regular disk file")
	}
	return os.NewFile(uintptr(handle), name), nil
}

func packChangeTime(*os.File) (time.Time, error) { return time.Time{}, errors.ErrUnsupported }
