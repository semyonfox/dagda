package cli

import (
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/ingest"
	"github.com/semyonfox/dagda/engine/internal/report"
)

type reportOptions struct {
	command       string
	filter        report.Filter
	dimensions    []report.Dimension
	limit         int
	asJSON        bool
	jsonl         bool
	otlp          string
	plainOutput   bool
	noColor       bool
	verbose       bool
	noCache       bool
	noHistory     bool
	compact       bool
	noCost        bool
	imports       pathList
	defaultWindow bool
}

func parseReportOptions(cmd string, args []string) (reportOptions, error) {
	opts := reportOptions{command: cmd}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var agents, models, projects, sessions stringList
	var allTime bool
	fs.BoolVar(&allTime, "all-time", false, "")
	fs.BoolVar(&allTime, "a", false, "")
	since := fs.String("since", "", "")
	until := fs.String("until", "", "")
	last := fs.Int("last", 0, "")
	zone := fs.String("timezone", "", "")
	subagents := fs.String("subagents", "include", "")
	breakdown := fs.Bool("breakdown", false, "")
	groupBy := fs.String("group-by", "", "")
	fs.BoolVar(&opts.plainOutput, "plain", false, "")
	fs.BoolVar(&opts.asJSON, "json", false, "")
	fs.BoolVar(&opts.jsonl, "jsonl", false, "")
	fs.StringVar(&opts.otlp, "otlp", "", "")
	fs.IntVar(&opts.limit, "limit", 0, "")
	fs.BoolVar(&opts.noColor, "no-color", false, "")
	fs.BoolVar(&opts.verbose, "verbose", false, "")
	fs.BoolVar(&opts.noCache, "no-cache", false, "")
	fs.BoolVar(&opts.noHistory, "no-history", false, "")
	fs.BoolVar(&opts.compact, "compact", false, "")
	fs.BoolVar(&opts.noCost, "no-cost", false, "")
	fs.Var(&agents, "agent", "")
	fs.Var(&models, "model", "")
	fs.Var(&projects, "project", "")
	fs.Var(&sessions, "session", "")
	fs.Var(&opts.imports, "import", "")
	positional, err := parseFlags(fs, args)
	if err != nil {
		return opts, err
	}
	// `dagda project dagda` reads better than `dagda project --project dagda`
	named := map[string]*stringList{"project": &projects, "model": &models, "session": &sessions}[cmd]
	if named == nil && len(positional) > 0 {
		return opts, fmt.Errorf("unexpected report arguments: %s", strings.Join(positional, " "))
	}
	for _, name := range positional {
		if err := named.Set(name); err != nil {
			return opts, err
		}
	}
	stdin := 0
	for _, path := range opts.imports {
		if path == "-" {
			stdin++
		}
	}
	if stdin > 1 {
		return opts, fmt.Errorf("--import - reads stdin, so it can only be given once")
	}
	if opts.limit < 0 {
		return opts, fmt.Errorf("--limit must not be negative")
	}
	if opts.otlp != "" && (cmd != "turns" || opts.jsonl || opts.asJSON) {
		return opts, fmt.Errorf("--otlp is for dagda turns on its own; it sends every call instead of printing")
	}
	if opts.jsonl && cmd != "turns" {
		return opts, fmt.Errorf("--jsonl is for dagda turns, which writes one line per call")
	}
	if opts.jsonl && opts.asJSON {
		return opts, fmt.Errorf("--jsonl and --json are different formats; use one")
	}
	opts.asJSON = opts.asJSON || opts.jsonl
	if opts.noCost && opts.asJSON {
		return opts, fmt.Errorf("--no-cost only changes tables; JSON keeps its cost fields")
	}
	if opts.noCost && cmd == "summary" {
		return opts, fmt.Errorf("the summary ranks by cost; use --no-cost with daily, model or project")
	}
	// every day and hour key formats in time.Local, so the flag sets it for
	// the whole run. reset it otherwise, since the MCP server parses many
	// requests in one process
	time.Local = systemZone
	if *zone != "" {
		loc, err := time.LoadLocation(*zone)
		if err != nil {
			return opts, fmt.Errorf("unknown --timezone %q, expected an IANA name such as Europe/Dublin", *zone)
		}
		time.Local = loc
	}
	limitSet, lastSet := false, false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "limit":
			limitSet = true
		case "last":
			lastSet = true
		}
	})
	if cmd == "summary" && !limitSet {
		opts.limit = 7
	}
	if cmd == "turns" && !limitSet {
		opts.limit = 10
	}
	if err := checkAgents(agents); err != nil {
		return opts, err
	}
	opts.filter = report.Filter{
		From: *since, To: *until,
		Agents: agents, Models: models, Projects: projects, Sessions: sessions, Subagents: *subagents,
	}
	f := &opts.filter
	if allTime && (f.From != "" || f.To != "") {
		return opts, fmt.Errorf("--all-time cannot be combined with --since or --until")
	}
	if lastSet && *last < 1 {
		return opts, fmt.Errorf("--last must be at least 1")
	}
	if *last > 0 {
		if allTime || f.From != "" || f.To != "" {
			return opts, fmt.Errorf("--last cannot be combined with --all-time, --since or --until")
		}
		now := time.Now()
		f.From, f.To = lastPeriods(cmd, *last, now), now.Format("2006-01-02")
	}
	if (cmd == "summary" || cmd == "card") && !allTime && f.From == "" && f.To == "" {
		now := time.Now()
		f.From = report.CalendarDay(now).AddDate(0, 0, -29).Format("2006-01-02")
		f.To = now.Format("2006-01-02")
		opts.defaultWindow = true
	}
	if f.From != "" && f.To != "" && f.From > f.To {
		return opts, fmt.Errorf("--since must not be after --until")
	}
	for _, date := range []string{f.From, f.To} {
		if date != "" {
			if _, err := time.Parse("2006-01-02", date); err != nil {
				return opts, fmt.Errorf("bad date %q, expected YYYY-MM-DD", date)
			}
		}
	}
	switch f.Subagents {
	case "include", "only", "exclude":
	default:
		return opts, fmt.Errorf("--subagents must be include, only or exclude")
	}
	if *breakdown && *groupBy != "" {
		return opts, fmt.Errorf("--breakdown is --group-by model; use one or the other")
	}
	spec := *groupBy
	dims, err := report.ParseDimensions(spec)
	if err != nil {
		return opts, err
	}
	opts.dimensions = defaultDimensions(cmd, spec, *breakdown, dims)
	// a project report narrowed to named projects is only useful with its models
	if cmd == "project" && len(projects) > 0 && spec == "" && !*breakdown {
		opts.dimensions = []report.Dimension{report.DimModel}
	}
	return opts, nil
}

func checkAgents(agents []string) error {
	var cursorIDE, cursorSDK bool
	for _, agent := range agents {
		if !ingest.KnownAgent(agent) {
			return fmt.Errorf("unknown agent %q; use `dagda agents` to list supported identifiers", agent)
		}
		if reason := ingest.SourceLimitation(agent); reason != "" {
			return fmt.Errorf("%s: %s", agent, reason)
		}
		cursorIDE = cursorIDE || strings.EqualFold(agent, "cursor")
		cursorSDK = cursorSDK || strings.EqualFold(agent, "cursor-agent")
	}
	if cursorIDE && cursorSDK && ingest.CursorCSVConfigured() {
		return fmt.Errorf("the Cursor CSV export and SDK results may contain the same usage without shared request IDs; select --agent cursor or --agent cursor-agent separately")
	}
	return nil
}

// systemZone is the zone the process started in, before any --timezone
var systemZone = time.Local

// lastPeriods is the first day of the current period and the n-1 before it
func lastPeriods(cmd string, n int, now time.Time) string {
	day := report.CalendarDay(now)
	switch cmd {
	case "weekly":
		monday := day.AddDate(0, 0, -((int(day.Weekday()) + 6) % 7))
		return monday.AddDate(0, 0, -7*(n-1)).Format("2006-01-02")
	case "monthly":
		first := time.Date(day.Year(), day.Month(), 1, 0, 0, 0, 0, time.UTC)
		return first.AddDate(0, -(n - 1), 0).Format("2006-01-02")
	}
	return day.AddDate(0, 0, -(n - 1)).Format("2006-01-02")
}

func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var options, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			positional = append(positional, arg)
			continue
		}
		options = append(options, arg)
		name, _, inlineValue := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		if inlineValue {
			continue
		}
		f := fs.Lookup(name)
		if f == nil {
			continue
		}
		if boolean, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && boolean.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			options = append(options, args[i])
		}
	}
	return positional, fs.Parse(options)
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	// Accept both repeated flags and a single comma-separated value, because
	// both spellings are what people reach for.
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*s = append(*s, part)
		}
	}
	return nil
}

// pathList is a repeatable flag whose values are taken whole, since a path
// may contain a comma.
type pathList []string

func (p *pathList) String() string { return strings.Join(*p, ",") }
func (p *pathList) Set(v string) error {
	if v == "" {
		return fmt.Errorf("--import needs a file path")
	}
	*p = append(*p, v)
	return nil
}

func defaultDimensions(cmd, spec string, breakdown bool, dims []report.Dimension) []report.Dimension {
	if len(dims) > 0 {
		return dims
	}
	if breakdown {
		return []report.Dimension{report.DimModel}
	}
	if spec != "" {
		return nil
	}
	switch cmd {
	case "model", "summary", "project":
		return nil
	}
	return []report.Dimension{report.DimModel}
}
