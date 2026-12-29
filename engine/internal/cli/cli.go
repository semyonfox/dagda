package cli

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"os"
	"runtime/debug"
	"strings"
)

// Version is stamped at build time with -ldflags.
var Version = "dev"

func version() string {
	if Version != "dev" {
		return Version
	}
	if info, ok := debug.ReadBuildInfo(); ok && strings.HasPrefix(info.Main.Version, "v") {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return Version
}

func Main(args []string) int {
	delayGC()
	if len(args) < 2 {
		return cmdReport("summary", nil)
	}
	name, rest := args[1], args[2:]
	switch name {
	case "help", "--help", "-h":
		if len(rest) == 0 {
			printHelp("")
			return 0
		}
		if len(rest) != 1 {
			return commandError("help", fmt.Errorf("help accepts one command name"))
		}
		if rest[0] == "help" || rest[0] == "--help" || rest[0] == "-h" {
			printHelp("")
			return 0
		}
		command, ok := findCommand(rest[0])
		if !ok {
			return commandError("help", fmt.Errorf("unknown command %q", rest[0]))
		}
		printHelp(command.name)
		return 0
	}
	command, ok := findCommand(name)
	if !ok {
		if strings.HasPrefix(name, "-") {
			return cmdReport("summary", args[1:])
		}
		return commandError("", fmt.Errorf("unknown command %q", name))
	}
	if command.report {
		return cmdReport(command.name, rest)
	}
	switch command.name {
	case "agents":
		return cmdAgents(rest)
	case "export":
		return cmdExport(rest)
	case "price":
		return cmdPrice(rest)
	case "turns":
		return cmdTurns(rest)
	case "mcp":
		return cmdMCP(rest)
	case "card":
		return cmdCard(rest)
	case "statusline":
		return cmdStatusline(rest)
	case "version":
		if len(rest) == 1 && (rest[0] == "--help" || rest[0] == "-h") {
			printHelp("version")
			return 0
		}
		if len(rest) != 0 {
			return commandError("version", fmt.Errorf("version accepts no arguments"))
		}
		fmt.Printf("dagda %s\n", version())
		return 0
	}
	return commandError("", fmt.Errorf("unknown command %q", name))
}

func commandError(command string, err error) int {
	fmt.Fprintf(os.Stderr, "dagda: %v\n", err)
	hint := "dagda help"
	if command != "" && command != "help" {
		hint += " " + command
	}
	fmt.Fprintf(os.Stderr, "Run `%s` for usage.\n", hint)
	return 2
}

func failed(err error) int {
	fmt.Fprintf(os.Stderr, "dagda: %v\n", err)
	return 1
}

func printWarnings(errs []error) {
	for _, err := range errs {
		fmt.Fprintf(os.Stderr, "dagda: warning: %v\n", err)
	}
}

func writeJSON(v any) int {
	enc := jsontext.NewEncoder(os.Stdout, json.DefaultOptionsV1(), jsontext.WithIndent("  "))
	if err := jsonv2.MarshalEncode(enc, v); err != nil {
		return failed(err)
	}
	return 0
}
