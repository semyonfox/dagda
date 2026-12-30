package cli

import (
	"fmt"
	"strings"
)

type commandSpec struct {
	name, description string
	aliases           []string
	report            bool
	// hook commands are run by another program, not typed by the user
	hook bool
}

var commands = []commandSpec{
	{name: "summary", description: "usage overview; default is the last 30 days", report: true},
	{name: "hourly", description: "usage by hour", report: true},
	{name: "daily", description: "usage by day", report: true},
	{name: "weekly", description: "usage by ISO week", report: true},
	{name: "monthly", description: "usage by month", report: true},
	{name: "session", aliases: []string{"sessions"}, description: "usage by session", report: true},
	{name: "model", aliases: []string{"models"}, description: "usage by model", report: true},
	{name: "project", aliases: []string{"projects"}, description: "usage by project", report: true},
	{name: "turns", description: "most expensive calls and cache misses"},
	{name: "card", description: "a PNG of your usage to share"},
	{name: "agents", aliases: []string{"providers"}, description: "provider coverage and detected source paths"},
	{name: "export", description: "write usage records for --import on another machine"},
	{name: "price", description: "effective-dated rates for one or more models"},
	{name: "statusline", description: "Claude Code status line hook; records plan windows", hook: true},
	{name: "mcp", description: "MCP server on stdio for coding agents", hook: true},
	{name: "version", aliases: []string{"--version", "-v"}, description: "build version"},
}

func findCommand(name string) (commandSpec, bool) {
	for _, command := range commands {
		if name == command.name {
			return command, true
		}
		for _, alias := range command.aliases {
			if name == alias {
				return command, true
			}
		}
	}
	return commandSpec{}, false
}

func printHelp(name string) {
	if name == "" {
		fmt.Print(`Dagda - local usage and cost reports for AI coding agents

USAGE
  dagda [command] [flags]

REPORTS
`)
		for _, command := range commands {
			if command.report || command.name == "turns" || command.name == "card" {
				fmt.Printf("  %-10s %s\n", command.name, command.description)
			}
		}
		fmt.Print("  Timeline and session rows nest by model; model and project stay flat.\n")
		fmt.Print("\nLOOKUP\n")
		for _, command := range commands {
			if !command.report && !command.hook && command.name != "version" && command.name != "export" && command.name != "turns" && command.name != "card" {
				fmt.Printf("  %-10s %s\n", command.name, command.description)
			}
		}
		fmt.Print("\nMACHINES\n")
		if command, ok := findCommand("export"); ok {
			fmt.Printf("  %-10s %s\n", command.name, command.description)
		}
		fmt.Print("\nHOOKS\n")
		for _, command := range commands {
			if command.hook {
				fmt.Printf("  %-10s %s\n", command.name, command.description)
			}
		}
		fmt.Print(`
HELP
  help [command]      focused command help; also COMMAND --help
  version             build version; also -v or --version

COMMON REPORT FLAGS
  --all-time, -a      include all available history
  --agent NAME        select agents; repeatable or comma-separated
  --json              machine-readable output
  --plain             omit summary charts and the startup spinner

EXAMPLES
  dagda -a
  dagda daily --agent claude,codex --since 2026-09-01
  dagda agents --installed
  dagda agents cursor
  dagda help summary

Aliases: sessions, models, projects, providers.
Run dagda help COMMAND for all flags, date defaults and examples.
`)
		return
	}
	command, _ := findCommand(name)
	fmt.Printf("Dagda %s - %s\n\n", name, command.description)
	if command.report {
		switch name {
		case "project", "model", "session":
			fmt.Printf("USAGE\n  dagda %s [NAME ...] [flags]\n", name)
		default:
			fmt.Printf("USAGE\n  dagda %s [flags]\n", name)
		}
		if len(command.aliases) > 0 {
			fmt.Printf("  Aliases: %s\n", strings.Join(command.aliases, ", "))
		}
		if name == "summary" {
			fmt.Print("\nDefaults to the last 30 local calendar days. Use -a for all history.\nFlags without a command, such as dagda -a, run summary.\n")
		} else {
			fmt.Print("\nIncludes all available history unless date filters are supplied.\n")
		}
		switch name {
		case "daily", "weekly", "monthly", "session":
			fmt.Print("Includes a model breakdown by default; --group-by none gives flat rows.\n")
		}
		switch name {
		case "session":
			fmt.Print("Names are session id prefixes, as in dagda session 5e2c0a91.\n")
		case "model":
			fmt.Print("Names filter models like --model, as in dagda model opus.\n")
		case "project":
			fmt.Print("Projects are flat by default; --group-by model adds model detail.\nNarrow terminals shorten project names in the middle. Use --json for full names.\nNaming projects, as in dagda project dagda, shows each one by model.\n")
		case "summary":
			fmt.Print("Charts stay flat; --group-by adds breakdowns to JSON output.\n")
		}
		fmt.Print(reportFlagsHelp)
		if name == "summary" {
			fmt.Print("\nSummary JSON includes all rows regardless of the chart limit.\n")
		}
		fmt.Printf("\nEXAMPLE\n  dagda %s --all-time --agent claude,codex\n", name)
		return
	}
	switch name {
	case "turns":
		fmt.Print(`USAGE
  dagda turns [flags]

Ranks single calls by list cost, then lists cache misses: calls in one
session and model that sent most of the previous prompt again instead of
reading it from cache. EXTRA is what the call cost above the same tokens at
the cache-read rate. A long IDLE gap usually means the cache expired.
Subagent calls are ranked but not checked for misses.
Includes all history unless date filters are supplied.
` + reportFlagsHelp + `
Both lists show 10 rows by default; the miss count and extra cost cover all.

--jsonl writes every matched call instead, one JSON object per line, for jq,
DuckDB or a log pipeline. An unpriced call has "unpriced": true and cost 0.

--otlp URL sends every matched call as an OpenTelemetry log record over
OTLP/HTTP JSON to a collector, such as http://127.0.0.1:4318. Records carry
service.name=dagda, tokens, list cost, model, agent, session, project and
branch. This is the one report that sends usage off the machine, and only
to the URL given. Sending a range twice sends its calls twice; Loki drops
exact repeats, other backends may not. Many backends refuse old timestamps,
so pair it with --since or --last.

EXAMPLES
  dagda turns --last 7
  dagda turns --project dagda --json
  dagda turns -a --jsonl > calls.jsonl
  dagda turns --last 1 --otlp http://127.0.0.1:4318
`)
	case "card":
		fmt.Print(`USAGE
  dagda card [--output FILE.png] [--light] [flags]

Draws a till receipt of your usage to post: your top models and their list
prices, tokens, cache reads, sessions, every day, longest run of days and top
agents. Defaults to the last 30 days.

The picture and this command's messages leave out projects, paths, branches,
sessions and accounts. Agents and models outside Dagda's public lists count as
"everything else". A mistyped flag is still repeated back to you.

FLAGS
  --output, -o FILE   where to write it; default dagda-card.png
  --light             light background instead of dark
  --no-cost           show tokens instead of list prices
` + reportFlagsHelp + `
EXAMPLES
  dagda card
  dagda card -a --no-cost -o all-time.png
`)
	case "mcp":
		fmt.Print(`USAGE
  dagda mcp

Serves Dagda to a coding agent over the Model Context Protocol on stdin and
stdout. Its tools are read-only: usage_report, expensive_calls, list_agents
and model_price. Each call runs dagda once with --json, so answers match the
command line. Usage stays on this machine; only the agent you connect sees it.

  claude mcp add dagda -- dagda mcp
  codex mcp add dagda -- dagda mcp

FLAGS
  --help, -h          show this help
`)
	case "statusline":
		fmt.Print(`USAGE
  dagda statusline

Reads the JSON Claude Code passes to a status line command on stdin, records
the subscription windows in it (rate_limits.five_hour and seven_day) under the
user cache directory, and prints them on one line, so it can be the status
line itself. In ~/.claude/settings.json:

  { "statusLine": { "type": "command", "command": "dagda statusline" } }

The release archives also ship dagda-statusline, the same hook in a smaller
binary that starts faster on every render. Use "dagda-statusline" as the
command when it is installed.

Windows appear only for Claude Pro and Max subscribers and only after the
first response in a session. The summary shows the latest recorded windows
next to Codex's, which come from its own session logs without a hook.

FLAGS
  --help, -h          show this help
`)
	case "agents":
		fmt.Print(`USAGE
  dagda agents [NAME ...] [flags]
  dagda providers [NAME ...] [flags]

Shows the full catalog by default. Names are case-insensitive identifiers.
This checks source paths without scanning usage. A detected path does not prove
that the source contains measured usage or complete history.

FLAGS
  --installed         show only entries with detected source paths
  --json              machine-readable catalog
  --help, -h          show this help

EXAMPLES
  dagda agents --installed
  dagda agents cursor copilot
  dagda providers --json kimi kimicode
`)
	case "export":
		fmt.Print(`USAGE
  dagda export --output FILE
  dagda export | dagda --import -

Writes this machine's deduplicated usage records, compressed, for a report on
another machine to merge with --import FILE, or --import - from a pipe.
Records are unpriced and cover all history. The other machine applies its own
prices, filters and project grouping, and drops any call it already has, such
as a session copied between machines. Records hold session ids, project
paths and each project's origin URL without credentials, never transcripts.
A project the other machine has cloned elsewhere joins that clone by its
origin. Use the same dagda version on both machines.

FLAGS
  --output, -o FILE   write the records to FILE; use this on Windows
                      PowerShell, whose > and | re-encode binary output
  --agent NAME        repeatable or comma-separated; default is every agent
  --no-cache          read source logs without reading or updating the cache
  --no-history        skip saved usage and leave it unchanged
  --help, -h          show this help

EXAMPLES
  ssh laptop dagda export | dagda -a --import -
  dagda export -o laptop.dagda
  dagda -a --import laptop.dagda --import desktop.dagda
`)
	case "price":
		fmt.Print(`USAGE
  dagda price MODEL [MODEL ...] [flags]

Shows API list rates per million tokens and their effective dates.
This looks up pricing without scanning usage logs.

FLAGS
  --no-color          disable colour; also honours NO_COLOR
  --help, -h          show this help

EXAMPLE
  dagda price gpt-5.6-luna --no-color
`)
	case "version":
		fmt.Print("USAGE\n  dagda version\n  dagda --version\n  dagda -v\n")
	}
}

const reportFlagsHelp = `
FILTERS
  --all-time, -a      include all history, including undated records
  --since DATE        include usage on or after DATE (YYYY-MM-DD)
  --until DATE        include usage on or before DATE
  --last N            the current and N-1 previous periods: weeks for
                      weekly, months for monthly, days otherwise
                      date bounds cannot be combined with --all-time
  --timezone ZONE     IANA zone for days and hours, e.g. Europe/Dublin;
                      default is the system zone
  --agent NAME        repeatable or comma-separated; use dagda agents for names
  --model NAME        repeatable or comma-separated model id
  --project NAME      repeatable path, folder name or printed label
                      model and project fall back to a substring, then a
                      near spelling, and say what they matched
  --session ID        repeatable session id or id prefix
  --subagents MODE    include (default), only, or exclude

GROUPING
  --group-by DIMS     comma-separated hour, day, week, month, agent, model,
                      provider, project, branch, session; none for flat

OUTPUT
  --json              machine-readable output
  --plain             omit summary charts and the startup spinner
  --compact           abbreviate counts in detailed tables
  --no-cost           leave dollar figures out of a table, for sharing
  --no-color          disable colour; also honours NO_COLOR
  --help, -h          show this command's help

SCANNING
  --import FILE       merge records from dagda export on another machine;
                      repeatable, - reads stdin, and calls already counted
                      here are dropped
  --no-cache          read source logs without reading or updating the cache
  --no-history        skip saved usage and leave it unchanged
  --verbose           show scan, cache and duplicate diagnostics

ROWS
  --limit N           cap on displayed rows; 0 means no cap
                      summary charts default to 7, detailed tables to all rows
`
