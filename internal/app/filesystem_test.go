package app

import "os"

// testFreeBytes is the free space every library root reports in tests.
const testFreeBytes = int64(1) << 40

// The movie and TV free-space rules read the library root's real free space,
// and test releases are several GiB. On a host whose temporary directory is
// nearly full (a shared CI or dev volume), every grab in the package was
// refused with FreeSpace ("release was not grabbed") and passed on rerun.
// Tests that exercise the refusal inject their own readings.
func init() {
	availableDirectoryBytes = func(*os.Root) (*int64, error) {
		free := testFreeBytes
		return &free, nil
	}
}
