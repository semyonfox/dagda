//go:build !linux && !darwin

package ingest

import "io/fs"

func logIdentity(fs.FileInfo) (uint64, int64) { return 0, 0 }
