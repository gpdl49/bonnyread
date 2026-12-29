//go:build !linux && !darwin

package placement

import "os"

// cloneFile reports that reflink is unavailable. Windows ReFS block cloning
// (FSCTL_DUPLICATE_EXTENTS_TO_FILE) is not implemented yet, so placements
// fall back to a hardlink or a verified copy.
func cloneFile(*os.Root, *os.File, string, *os.Root, string) (bool, error) {
	return false, nil
}
