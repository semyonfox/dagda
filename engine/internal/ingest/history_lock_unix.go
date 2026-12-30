//go:build !windows

package ingest

import (
	"os"

	"golang.org/x/sys/unix"
)

func lockHistory(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) }

var errLocked error = unix.EWOULDBLOCK
