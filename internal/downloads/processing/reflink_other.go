//go:build !linux

package processing

import (
	"errors"
	"os"
)

func reflink(*os.File, *os.File) error { return errors.ErrUnsupported }
