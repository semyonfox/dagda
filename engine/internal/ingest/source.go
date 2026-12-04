package ingest

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"strings"
	"sync"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// hash embedded parser source so a rebuild of unchanged readers can reuse the scan cache
//
//go:embed *.go
var parserFiles embed.FS

var parserVersion = sync.OnceValue(func() string {
	h := sha256.New()
	h.Write(model.Source)
	// embed returns names sorted, so the hash is stable
	entries, _ := fs.ReadDir(parserFiles, ".")
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, _ := parserFiles.ReadFile(name)
		h.Write([]byte(name + "\x00"))
		h.Write(raw)
	}
	return hex.EncodeToString(h.Sum(nil))
})
