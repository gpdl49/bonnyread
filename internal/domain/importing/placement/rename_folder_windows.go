package placement

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func renameDirectoryNoReplace(dir *os.Root, from, to string) error {
	return withDirectory(dir, func(parent windows.Handle) error {
		handle, err := OpenAt(parent, from, windows.DELETE, windows.FILE_DIRECTORY_FILE)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(handle)
		// FILE_RENAME_INFORMATION has the same layout as FILE_LINK_INFORMATION.
		const fileRenameInformation = 10
		info := fileLinkInfo{RootDirectory: parent}
		name, err := windows.UTF16FromString(to)
		if err != nil {
			return err
		}
		if len(name) > len(info.FileName) {
			return windows.ERROR_FILENAME_EXCED_RANGE
		}
		copy(info.FileName[:], name)
		info.FileNameLength = uint32((len(name) - 1) * 2)
		var status windows.IO_STATUS_BLOCK
		return ntError(windows.NtSetInformationFile(handle, &status, (*byte)(unsafe.Pointer(&info)),
			uint32(unsafe.Sizeof(info)), fileRenameInformation))
	})
}
