package cli

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/semyonfox/dagda/engine/internal/statusline"
)

func cmdStatusline(args []string) int {
	fs := flag.NewFlagSet("statusline", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rest, err := parseFlags(fs, args)
	if err == flag.ErrHelp {
		printHelp("statusline")
		return 0
	}
	if err != nil {
		return commandError("statusline", err)
	}
	if len(rest) > 0 {
		return commandError("statusline", fmt.Errorf("unexpected argument %q", rest[0]))
	}
	warn := func(err error) { fmt.Fprintf(os.Stderr, "dagda: warning: %v\n", err) }
	if err := statusline.Run(os.Stdin, os.Stdout, warn); err != nil {
		return commandError("statusline", err)
	}
	return 0
}
