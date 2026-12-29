package blackhole

import (
	"io/fs"
	"syscall"
)

func changeTime(info fs.FileInfo) [2]int64 {
	stamp := info.Sys().(*syscall.Stat_t).Ctimespec
	return [2]int64{int64(stamp.Sec), int64(stamp.Nsec)}
}
