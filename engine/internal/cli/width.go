package cli

import (
	"io"
	"os"
	"strconv"
)

// zero signals a redirected stream or unknown width, so callers leave output unconstrained
func outputWidth(w io.Writer) int {
	if n, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && n > 0 {
		return n
	}
	if f, ok := w.(*os.File); ok {
		return terminalWidth(f)
	}
	return 0
}
