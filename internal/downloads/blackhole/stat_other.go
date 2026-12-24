//go:build !darwin && !linux

package blackhole

import "io/fs"

// Filesystems on other platforms are observed using identity, size and mtime.
func changeTime(fs.FileInfo) [2]int64 { return [2]int64{} }
