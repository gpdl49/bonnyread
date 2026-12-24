package app

import (
	"os"

	"github.com/gpdl49/bonnyread/internal/placement"
)

func checkRootWritable(string) error { return placement.ErrDurablePlacementUnsupported }

// Require a real free-space measurement before import can proceed.
func availableDirectoryBytes(*os.Root) (*int64, error) {
	return nil, placement.ErrDurablePlacementUnsupported
}

// The download client's sample is usable only for a verified shared volume.
func sameFilesystem(string, string) bool { return false }
