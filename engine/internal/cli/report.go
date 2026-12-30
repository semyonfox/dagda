package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/semyonfox/dagda/engine/internal/ingest"
	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/plans"
	"github.com/semyonfox/dagda/engine/internal/planstore"
	"github.com/semyonfox/dagda/engine/internal/pricing"
	"github.com/semyonfox/dagda/engine/internal/projectmeta"
	"github.com/semyonfox/dagda/engine/internal/report"
)

func cmdReport(cmd string, args []string) int {
	opts, err := parseReportOptions(cmd, args)
	if err == flag.ErrHelp {
		printHelp(cmd)
		return 0
	}
	if err != nil {
		return commandError(cmd, err)
	}
	f, agents := opts.filter, opts.filter.Agents
	// a bad plans file is a data problem, not a usage one, so it exits 1 like
	// a bad import rather than pointing at the command's help
	cfg, err := plans.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "dagda: billing configuration: %v\n", err)
		return 1
	}
	if err := unknownSubscriptionAgent(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "dagda: billing configuration: %v\n", err)
		return 1
	}
	payments, err := recordedPayments(cfg, f)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dagda: billing configuration: %v\n", err)
		return 1
	}
	progress := startProgress(os.Stderr, progressEnabled(opts.asJSON || opts.plainOutput), "Checking for updated prices...")
	defer progress.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	data, err := collect(ctx, opts, progress)
	if errors.Is(err, errNoSources) && payments != nil && len(payments.Totals) > 0 {
		err = nil
	}
	if err != nil {
		progress.Stop()
		return failed(err)
	}
	defer finishScan(data.res)
	res, tbl, lineage, scanners := data.res, data.tbl, data.lineage, data.scanners

	g := report.Daily
	switch cmd {
	case "hourly":
		g = report.Hourly
	case "weekly":
		g = report.Weekly
	case "monthly":
		g = report.Monthly
	}
	progress.Update("Calculating usage and costs...")
	var windows []model.PlanWindow
	var planErrs []error
	var windowReads sync.WaitGroup
	if cmd == "summary" {
		windowReads.Go(func() { windows, planErrs = ingest.PlanWindows(ctx, scanners) })
	}
	rep := report.BuildTables(opts.tables(), res.Turns, tbl, f, g, res.Duplicates, opts.dimensions, lineage)
	rep.RecordedPayments = payments
	rep.ImportedDuplicates, rep.ImportedUnkeyed = res.ImportedDuplicates, res.ImportedUnkeyed
	if cmd == "summary" {
		rep.Previous = previousPeriod(res.Turns, tbl, f, lineage)
		// drop expired windows here so JSON and the table agree
		windowReads.Wait()
		rep.PlanWindows = planstore.Live(windows, time.Now())
		res.Errors = append(res.Errors, planErrs...)
	}
	progress.Stop()
	printWarnings(data.warnings(res))
	printRetained(rep.Totals.RetainedRecords)
	printFilterMatches(rep.FilterMatches)
	if opts.verbose && data.cacheDir != "" {
		fmt.Fprintf(os.Stderr, "dagda: scan cache: %d hit(s), %d miss(es)\n", res.CacheHits, res.CacheMisses)
	}

	if opts.asJSON {
		return writeJSON(view(cmd, rep))
	}
	charges, err := planCharges(cfg, rep, agents)
	if err != nil {
		fmt.Fprintf(os.Stderr, "dagda: billing configuration: %v\n", err)
		return 1
	}
	if cmd == "summary" {
		renderOverview(os.Stdout, rep, opts.limit, colorEnabled(opts.noColor), opts.verbose, !opts.plainOutput, charges)
		if opts.defaultWindow {
			// other reports default to all history, so say why this one is shorter
			fmt.Fprintln(os.Stdout, "\n    last 30 days by default · dagda -a for all history")
		}
		return 0
	}
	render(os.Stdout, cmd, rep, opts.limit, colorEnabled(opts.noColor), opts.verbose, opts.compact, charges, opts.noCost)
	return 0
}

func unknownSubscriptionAgent(cfg plans.Config) error {
	for _, s := range cfg.Subscriptions {
		if s.Agent != "" && !ingest.KnownAgent(s.Agent) {
			name := s.Name
			if name == "" {
				name = s.Agent
			}
			return fmt.Errorf("subscription %q: unknown agent %q", name, s.Agent)
		}
	}
	return nil
}

func finishScan(res *ingest.Result) { printWarnings(res.Wait()) }

func printRetained(n int) {
	if n > 0 {
		fmt.Fprintf(os.Stderr, "dagda: includes saved usage for %s missing from current logs (--no-history to exclude)\n", plural(n, "call"))
	}
}

func printFilterMatches(matches []report.FilterMatch) {
	for _, m := range matches {
		switch {
		case m.How == "none":
			fmt.Fprintf(os.Stderr, "dagda: no %s matches %q (`dagda %s` lists them)\n", m.Filter, m.Query, m.Filter)
		case m.Loose():
			fmt.Fprintf(os.Stderr, "dagda: %s %q matched %s\n", m.Filter, m.Query, strings.Join(m.Matches, ", "))
		}
	}
}

// previousPeriod totals the same filters over the window just before this
// one. All-time and open-ended reports have nothing to compare against
func previousPeriod(turns []*model.Record, tbl *pricing.Table, f report.Filter, lineage model.ProjectLineage) *report.Period {
	to := f.To
	if f.From != "" && to == "" {
		to = time.Now().Format("2006-01-02")
	}
	from, until, ok := report.PreviousWindow(f.From, to)
	if !ok {
		return nil
	}
	f.From, f.To = from, until
	return report.PeriodTotals(turns, tbl, f, lineage)
}

// validate the whole ledger before filters can hide an invalid entry
func recordedPayments(cfg plans.Config, f report.Filter) (*plans.PaymentSummary, error) {
	if len(cfg.Payments) == 0 {
		return nil, nil
	}
	for _, payment := range cfg.Payments {
		// a mistyped agent would otherwise drop out of --agent reports silently
		if payment.Agent != "" && !ingest.KnownAgent(payment.Agent) {
			return nil, fmt.Errorf("payment %q: unknown agent %q", payment.ID, payment.Agent)
		}
	}
	paid, err := plans.SummarizePayments(cfg.Payments, f.From, f.To, f.Agents)
	if err != nil {
		return nil, err
	}
	if len(f.Models) > 0 || len(f.Projects) > 0 || len(f.Sessions) > 0 ||
		(f.Subagents != "" && f.Subagents != "include") {
		return nil, nil
	}
	return &paid, nil
}

func readImports(paths []string) (all [][]model.Turn, warnings []error, err error) {
	for _, path := range paths {
		in, name := io.Reader(os.Stdin), "stdin"
		if path != "-" {
			f, err := os.Open(path)
			if err != nil {
				return nil, nil, err
			}
			defer f.Close()
			in, name = f, path
		}
		turns, sameReaders, err := ingest.ReadRecords(in)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		if !sameReaders {
			warnings = append(warnings, fmt.Errorf("%s was exported by a different dagda build; calls whose identities changed between builds may overlap", name))
		}
		all = append(all, turns)
	}
	return all, warnings, nil
}

var errNoSources = errors.New("no agent logs found")

func noSources(agents []string) error {
	var b strings.Builder
	if len(agents) > 0 {
		fmt.Fprintf(&b, " for %s", strings.Join(agents, ", "))
	} else {
		b.WriteString(". The usual places are:\n")
		for _, p := range ingest.UsualPaths() {
			fmt.Fprintf(&b, "  %-13s %s\n", p.Agent, p.Path)
		}
		b.WriteString("Use one of these agents once and run dagda again")
	}
	b.WriteString(". `dagda agents` lists every supported agent.\nLogs somewhere else? Set the agent's own variable, such as CLAUDE_CONFIG_DIR or CODEX_HOME.\nStill missing? https://github.com/semyonfox/dagda/issues")
	return fmt.Errorf("%w%s", errNoSources, b.String())
}

type collected struct {
	res            *ingest.Result
	tbl            *pricing.Table
	lineage        model.ProjectLineage
	lineageErr     error
	importWarnings []error
	scanners       []ingest.Scanner
	cacheDir       string
}

// collect reads imports, prices and every selected agent's logs. Imports go
// first so a bad file fails before a long scan
func collect(ctx context.Context, opts reportOptions, progress *progress) (*collected, error) {
	imported, importWarnings, err := readImports(opts.imports)
	if err != nil {
		return nil, err
	}
	// prices take a while to unpack the first time, so do it during the scan
	go func() { _, _ = pricing.Load() }()
	if !opts.noCache {
		ingest.PrepareCache()
	}
	progress.Update("Finding agent logs...")
	history, scanners, historyErr := ingest.Sources(opts.noHistory, opts.filter.Agents...)
	if historyErr != nil {
		importWarnings = append(importWarnings, fmt.Errorf("saved usage: %w", historyErr))
	}
	if len(scanners) == 0 && len(opts.imports) == 0 {
		tbl, err := pricing.Load()
		if err != nil {
			return nil, err
		}
		return &collected{res: &ingest.Result{}, tbl: tbl}, errors.Join(noSources(opts.filter.Agents), historyErr)
	}
	if opts.command == "summary" {
		ingest.CollectPlanWindows(scanners)
	}
	res, cacheDir, err := scanLocal(ctx, progress, scanners, opts.noCache, history, opts.readSince())
	if err != nil {
		return nil, err
	}
	tbl, err := pricing.Load()
	if err != nil {
		finishScan(res)
		return nil, err
	}
	for _, calls := range imported {
		res.Import(calls)
	}
	data := &collected{res: res, tbl: tbl, scanners: scanners, cacheDir: cacheDir, importWarnings: importWarnings}
	// session titles also come from the host's worktree history
	want := opts.tables()
	if opts.command == "turns" || want.Sessions || want.NeedsProjects(opts.filter, opts.dimensions) {
		data.lineage, data.lineageErr = projectmeta.LoadProjectLineage(ctx)
	}
	return data, nil
}

// readSince is a time before anything the report could show, or zero if it
// needs every log. The summary also totals the period before its own. Names
// are matched against all history, and imported calls can copy any local one.
func (o reportOptions) readSince() time.Time {
	f := o.filter
	if f.From == "" || len(f.Models)+len(f.Projects)+len(f.Sessions)+len(o.imports) > 0 {
		return time.Time{}
	}
	from := f.From
	if o.command == "summary" {
		if before, _, ok := report.PreviousWindow(f.From, cmp.Or(f.To, time.Now().Format("2006-01-02"))); ok {
			from = before
		}
	}
	day, err := time.Parse("2006-01-02", from)
	if err != nil {
		return time.Time{}
	}
	// two days covers every time zone and a clock that was wrong
	return day.AddDate(0, 0, -2)
}

// warnings are what a run could still report around; res can carry more
// than the scan added, such as plan window errors
func (c *collected) warnings(res *ingest.Result) []error {
	out := slices.Clone(c.importWarnings)
	if c.lineageErr != nil {
		out = append(out, c.lineageErr)
	}
	return append(out, res.Errors...)
}

func scanLocal(ctx context.Context, progress *progress, scanners []ingest.Scanner, noCache bool, history string, since time.Time) (*ingest.Result, string, error) {
	if len(scanners) == 0 {
		return &ingest.Result{}, "", nil
	}
	progress.Update(fmt.Sprintf("Scanning logs from %d agents...", len(scanners)))
	cacheDir := ""
	if !noCache {
		if dir, err := os.UserCacheDir(); err == nil {
			cacheDir = filepath.Join(dir, "dagda", "scans")
		}
	}
	res, err := ingest.RunSaving(ctx, scanners, cacheDir, history, since)
	return res, cacheDir, err
}

// tablesFor lists the tables a command shows. view trims the report to match.
// only the JSON view, the overview and the card show a table by agent
func (o reportOptions) tables() report.Tables {
	switch o.command {
	case "summary":
		if o.asJSON {
			return report.AllTables
		}
		fallthrough
	case "card":
		return report.Tables{Agents: true, Models: true, Series: true}
	case "session":
		return report.Tables{Agents: o.asJSON, Sessions: true}
	case "model":
		return report.Tables{Agents: o.asJSON, Models: true}
	case "project":
		return report.Tables{Agents: o.asJSON, Projects: true}
	}
	return report.Tables{Agents: o.asJSON, Series: true}
}

func view(cmd string, rep *report.Report) any {
	if cmd == "summary" {
		return rep
	}
	type out struct {
		Command string          `json:"command"`
		Rows    []report.Bucket `json:"rows"`
		*report.Report
	}
	// Work on a copy so trimming the aggregates below never mutates the
	// caller's report.
	narrowed := *rep
	o := out{Command: cmd, Report: &narrowed}
	switch cmd {
	case "session":
		o.Rows = rep.Sessions
	case "model":
		o.Rows = rep.ByModel
	case "project":
		o.Rows = rep.ByProject
	default:
		o.Rows = rep.Series
	}
	o.Report.Series = nil
	if cmd != "model" {
		o.Report.ByModel = nil
	}
	if cmd != "project" {
		o.Report.ByProject = nil
	}
	if cmd != "session" {
		o.Report.Sessions = nil
	}
	return o
}
