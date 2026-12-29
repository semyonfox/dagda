package cli

import (
	"math"
	"os"
	"runtime"
	"runtime/debug"
)

// firstGC is how much memory a run may use before anything is collected.
const firstGC = 320 << 20

// delayGC skips garbage collection until a run is large. Most reports finish
// well below that, and collecting on the way there took a fifth of their CPU.
// After the first collection Go's own pacing takes over again.
func delayGC() {
	if os.Getenv("GOGC") != "" || os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	percent := debug.SetGCPercent(-1)
	debug.SetMemoryLimit(firstGC)
	runtime.AddCleanup(new([16]byte), func(percent int) {
		debug.SetGCPercent(percent)
		debug.SetMemoryLimit(math.MaxInt64)
	}, percent)
}
