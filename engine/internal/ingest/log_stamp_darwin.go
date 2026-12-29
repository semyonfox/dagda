package ingest

import (
	"io/fs"
	"syscall"
)

func logIdentity(info fs.FileInfo) (uint64, int64) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return stat.Ino, stat.Ctimespec.Nano()
	}
	return 0, 0
}
