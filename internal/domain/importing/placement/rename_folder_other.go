//go:build !linux && !darwin && !windows

package placement

import "os"

func renameDirectoryNoReplace(_ *os.Root, _, _ string) error {
	return ErrConflict
}
