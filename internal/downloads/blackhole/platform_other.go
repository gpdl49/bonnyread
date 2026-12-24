//go:build !darwin && !linux

package blackhole

import (
	"io/fs"
	"os"
)

const platformSupported = false

func fileID(fs.FileInfo) (FileID, error) { return FileID{}, ErrUnsupportedPlatform }

func linkAt(*os.File, string, *os.File, string) error { return ErrUnsupportedPlatform }

func changeTime(fs.FileInfo) [2]int64 { return [2]int64{} }
