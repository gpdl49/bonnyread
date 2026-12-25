package health

import "errors"

// POSIX mode bits cannot verify access under Windows ACLs.
func checkDirectoryAccess(string, bool) error { return errors.ErrUnsupported }

// FreeBytes returns an error when filesystem capacity cannot be measured.
func FreeBytes(string) (uint64, error) { return 0, errors.ErrUnsupported }

// Windows volumes are not compared; see SameFilesystem.
func sameDevice(string, string) (bool, error) { return false, errors.ErrUnsupported }
