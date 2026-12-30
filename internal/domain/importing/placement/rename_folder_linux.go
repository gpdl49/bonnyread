package placement

import (
	"os"

	"golang.org/x/sys/unix"
)

func renameDirectoryNoReplace(dir *os.Root, from, to string) error {
	fd, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer fd.Close()
	return unix.Renameat2(int(fd.Fd()), from, int(fd.Fd()), to, unix.RENAME_NOREPLACE)
}
