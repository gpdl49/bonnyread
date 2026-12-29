package placement

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// cloneFile reflinks reader into a new stage with FICLONE. The stage name is
// created exclusively, so a successful clone owns it.
func cloneFile(_ *os.Root, reader *os.File, _ string, target *os.Root, stage string) (linked bool, err error) {
	writer, err := target.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return false, err
	}
	defer func() {
		err = errors.Join(err, writer.Close())
		if !linked {
			err = errors.Join(err, ignoreMissing(target.Remove(stage)))
		}
	}()
	if err := unix.IoctlFileClone(int(writer.Fd()), int(reader.Fd())); err != nil {
		if cloneUnsupported(err) {
			return false, nil
		}
		return false, err
	}
	if err := writer.Sync(); err != nil {
		return false, err
	}
	return true, nil
}
