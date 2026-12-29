//go:build !linux

package ingest

import (
	"io/fs"
	"os"
)

func adviseSequential(*os.File, fs.FileInfo) {}
