package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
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
		if errors.Is(err, errNoSources) {
			err = errors.New(errNoLogs)
		}
		fmt.Fprintf(os.Stderr, "dagda: %v\n", err)
		return 1
	}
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
	rep := report.BuildWithProjectLineage(res.Turns, tbl, f, g, res.Duplicates, opts.dimensions, lineage)
	rep.RecordedPayments = payments
	rep.ImportedDuplicates, rep.ImportedUnkeyed = res.ImportedDuplicates, res.ImportedUnkeyed
	if cmd == "summary" {
		rep.Previous = previousPeriod(res.Turns, tbl, f, opts.dimensions, lineage)
		// only the overview shows plan windows, so only it pays for the lookup;
		// expired ones are dropped here so JSON and the table agree
		windows, planErrs := ingest.PlanWindows(ctx, scanners)
		rep.PlanWindows = planstore.Live(windows, time.Now())
		res.Errors = append(res.Errors, planErrs...)
	}
	progress.Stop()
	for _, e := range data.warnings(res) {
		fmt.Fprintf(os.Stderr, "dagda: warning: %v\n", e)
	}
	printFilterMatches(rep.FilterMatches)
	if opts.verbose && data.cacheDir != "" {
		fmt.Fprintf(os.Stderr, "dagda: scan cache: %d hit(s), %d miss(es)\n", res.CacheHits, res.CacheMisses)
	}

	if opts.asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(view(cmd, rep)); err != nil {
			fmt.Fprintf(os.Stderr, "dagda: %v\n", err)
			return 1
		}
		return 0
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
func previousPeriod(turns []model.Turn, tbl *pricing.Table, f report.Filter, dims []report.Dimension, lineage model.ProjectLineage) *report.Period {
	to := f.To
	if f.From != "" && to == "" {
		to = time.Now().Format("2006-01-02")
	}
	from, until, ok := report.PreviousWindow(f.From, to)
	if !ok {
		return nil
	}
	f.From, f.To = from, until
	prev := report.BuildWithProjectLineage(turns, tbl, f, report.Daily, 0, nil, lineage)
	return &report.Period{From: from, To: until, Cost: prev.Totals.Cost, Tokens: prev.Totals.Usage.Total(), Turns: prev.Totals.Turns}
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

func readImports(paths []string) ([]model.Turn, error) {
	var all []model.Turn
	for _, path := range paths {
		in, name := io.Reader(os.Stdin), "stdin"
		if path != "-" {
			f, err := os.Open(path)
			if err != nil {
				return nil, err
			}
			defer f.Close()
			in, name = f, path
		}
		turns, sameReaders, err := ingest.ReadRecords(in)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if !sameReaders {
			fmt.Fprintf(os.Stderr, "dagda: warning: %s was exported by a different dagda build; a call whose identity changed between builds counts twice\n", name)
		}
		all = append(all, turns...)
	}
	return all, nil
}

const errNoLogs = "no agent logs found on this machine (try `dagda agents --installed`)"

var errNoSources = errors.New("no agent logs or imports")

type collected struct {
	res        *ingest.Result
	tbl        *pricing.Table
	lineage    model.ProjectLineage
	lineageErr error
	scanners   []ingest.Scanner
	cacheDir   string
}

// collect reads imports, prices and every selected agent's logs. Imports go
// first so a bad file fails before a long scan
func collect(ctx context.Context, opts reportOptions, progress *progress) (*collected, error) {
	imported, err := readImports(opts.imports)
	if err != nil {
		return nil, err
	}
	tbl, err := pricing.Load()
	if err != nil {
		return nil, err
	}
	progress.Update("Finding agent logs...")
	scanners := ingest.Available(opts.filter.Agents...)
	if len(scanners) == 0 && len(opts.imports) == 0 {
		return &collected{res: &ingest.Result{}, tbl: tbl}, errNoSources
	}
	res, cacheDir, err := scanLocal(ctx, progress, scanners, opts.noCache)
	if err != nil {
		return nil, err
	}
	if len(opts.imports) > 0 {
		res.Import(imported)
	}
	lineage, lineageErr := projectmeta.LoadProjectLineage(ctx)
	return &collected{res: res, tbl: tbl, lineage: lineage, lineageErr: lineageErr, scanners: scanners, cacheDir: cacheDir}, nil
}

// warnings are what a run could still report around; res can carry more
// than the scan added, such as plan window errors
func (c *collected) warnings(res *ingest.Result) []error {
	var out []error
	if c.lineageErr != nil {
		out = append(out, c.lineageErr)
	}
	return append(out, res.Errors...)
}

func scanLocal(ctx context.Context, progress *progress, scanners []ingest.Scanner, noCache bool) (*ingest.Result, string, error) {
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
	res, err := ingest.RunCached(ctx, scanners, cacheDir)
	return res, cacheDir, err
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
