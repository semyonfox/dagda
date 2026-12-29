package ingest

import (
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// Linux doubles its read-ahead window for sequential reads. The hint is
// optional and the scan still works on filesystems that ignore it.
func adviseSequential(f *os.File, info fs.FileInfo) {
	if info.Size() >= 128<<10 && info.Mode().IsRegular() {
		_ = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_SEQUENTIAL)
	}
}

// a replacement can have the same size and modification time
func logIdentity(info fs.FileInfo) (uint64, int64) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return stat.Ino, stat.Ctim.Nano()
	}
	return 0, 0
}
