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
