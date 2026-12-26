package app

import (
	"os"

	"github.com/gpdl49/bonnyread/internal/placement"
)

func checkRootWritable(path string) error { return placement.DirectoryWritable(path) }

// Require a real free-space measurement before import can proceed.
func availableDirectoryBytes(dir *os.Root) (*int64, error) { return placement.AvailableBytes(dir) }
