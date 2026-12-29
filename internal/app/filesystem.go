package app

import (
	"os"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
)

func checkRootWritable(path string) error { return placement.DirectoryWritable(path) }

// availableDirectoryBytes measures a root's free space: the library
// free-space rule (EVL) and the import reserve check need a real reading.
// Tests replace it so the host disk's fill level cannot change a verdict.
var availableDirectoryBytes = func(dir *os.Root) (*int64, error) { return placement.AvailableBytes(dir) }
