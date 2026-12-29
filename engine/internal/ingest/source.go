package ingest

import (
	"embed"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"sync"

	"github.com/zeebo/xxh3"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// hash embedded parser source so a rebuild of unchanged readers can reuse the scan cache
//
//go:embed *.go
var parserFiles embed.FS

var parserVersion = sync.OnceValue(func() string {
	w := xxh3.New128()
	w.Write(model.Source)
	buf := make([]byte, 32<<10)
	// embed returns names sorted, so the hash is stable
	entries, _ := fs.ReadDir(parserFiles, ".")
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		w.WriteString(name + "\x00")
		if f, err := parserFiles.Open(name); err == nil {
			io.CopyBuffer(w, f, buf)
			f.Close()
		}
	}
	return fmt.Sprintf("%x", w.Sum128().Bytes())
})

// PrepareCache fingerprints the readers while the CLI looks for logs.
func PrepareCache() { go parserVersion() }
