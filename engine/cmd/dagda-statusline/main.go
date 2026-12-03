// Command dagda-statusline is dagda statusline as its own small binary.
//
// The status line runs on every render. The full dagda binary links the
// readers for every agent, and Go runs every linked package's init before
// main, so this one leaves them out and starts in a fraction of the time.
package main

import (
	"fmt"
	"os"

	"github.com/semyonfox/dagda/engine/internal/statusline"
)

const usage = `USAGE
  dagda-statusline

The same hook as dagda statusline, in a smaller binary that starts faster.
In ~/.claude/settings.json:

  { "statusLine": { "type": "command", "command": "dagda-statusline" } }
`

func main() {
	if len(os.Args) > 1 {
		if arg := os.Args[1]; arg == "-h" || arg == "--help" {
			fmt.Print(usage)
			return
		}
		fmt.Fprintf(os.Stderr, "dagda-statusline: unexpected argument %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
	warn := func(err error) { fmt.Fprintf(os.Stderr, "dagda-statusline: warning: %v\n", err) }
	if err := statusline.Run(os.Stdin, os.Stdout, warn); err != nil {
		fmt.Fprintf(os.Stderr, "dagda-statusline: %v\n", err)
		os.Exit(1)
	}
}
