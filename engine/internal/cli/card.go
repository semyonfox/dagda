package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/semyonfox/dagda/engine/internal/card"
	"github.com/semyonfox/dagda/engine/internal/ingest"
	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/pricing"
	"github.com/semyonfox/dagda/engine/internal/report"
)

func cmdCard(args []string) int {
	output, lightTheme, rest, err := cardFlags(args)
	if err != nil {
		return commandError("card", err)
	}
	opts, err := parseReportOptions("card", rest)
	if err == flag.ErrHelp {
		printHelp("card")
		return 0
	}
	if err == nil && opts.asJSON {
		err = fmt.Errorf("card writes an image; use summary --json for data")
	}
	if err != nil {
		return commandError("card", err)
	}
	progress := startProgress(os.Stderr, progressEnabled(opts.plainOutput), "Checking for updated prices...")
	defer progress.Stop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	data, err := collect(ctx, opts, progress)
	if err != nil {
		progress.Stop()
		return failed(cardScanError(err))
	}
	defer finishScan(data.res)
	rep := report.BuildTables(opts.tables(), data.res.Turns, data.tbl, opts.filter, report.Daily, data.res.Duplicates, []report.Dimension{report.DimAgent}, data.lineage)
	progress.Stop()
	printRetained(rep.Totals.RetainedRecords)
	if n := len(data.warnings(data.res)); n > 0 {
		fmt.Fprintf(os.Stderr, "dagda: %d warning(s) while reading logs, `dagda summary` shows them\n", n)
	}
	for _, m := range rep.FilterMatches {
		if m.How == "none" || m.Loose() {
			fmt.Fprintf(os.Stderr, "dagda: a --%s filter matched %d name(s), `dagda %s` lists them\n", m.Filter, len(m.Matches), m.Filter)
		}
	}
	if rep.MatchedTurns == 0 {
		fmt.Fprintln(os.Stderr, "dagda: no usage matched those filters")
		return 1
	}
	c, unnamed := cardFromReport(rep, opts, data.tbl)
	if unnamed > 0 {
		fmt.Fprintf(os.Stderr, "dagda: %d agent or model name(s) aren't on Dagda's public lists, so the card adds them to everything else\n", unnamed)
	}
	if err := writeCard(output, c, lightTheme); err != nil {
		return failed(err)
	}
	if output == defaultCardName {
		fmt.Fprintln(os.Stderr, "dagda: wrote "+output)
	} else {
		fmt.Fprintln(os.Stderr, "dagda: wrote the card to the file you named")
	}
	return 0
}

const defaultCardName = "dagda-card.png"

// people run this on a stream, so its messages leave out the paths and names
// that other commands print
func cardScanError(err error) error {
	if errors.Is(err, errNoSources) {
		return fmt.Errorf("%w, `dagda agents` lists every supported agent", errNoSources)
	}
	return errors.New("couldn't read the usage logs, `dagda summary` with the same flags shows why")
}

func writeCard(output string, c card.Card, lightTheme bool) error {
	tmp, err := os.CreateTemp(filepath.Dir(output), "."+filepath.Base(output)+".*")
	if err == nil {
		err = card.Write(tmp, c, lightTheme)
		if closeErr := tmp.Close(); err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(tmp.Name(), output)
		}
		os.Remove(tmp.Name())
	}
	if err == nil {
		return nil
	}
	var reason syscall.Errno
	if errors.As(err, &reason) {
		return fmt.Errorf("couldn't write the card: %w", reason)
	}
	return errors.New("couldn't write the card")
}

// cardFlags takes the card's own flags out before the report flags are parsed
func cardFlags(args []string) (output string, lightTheme bool, rest []string, err error) {
	output = defaultCardName
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, value, inline := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		switch {
		case strings.HasPrefix(arg, "-") && (name == "o" || name == "output"):
			if !inline {
				if i+1 >= len(args) {
					return "", false, nil, fmt.Errorf("%s needs a file name", arg)
				}
				i++
				value = args[i]
			}
			output = value
		case arg == "--light":
			lightTheme = true
		default:
			rest = append(rest, arg)
		}
	}
	if !strings.EqualFold(filepath.Ext(output), ".png") {
		return "", false, nil, fmt.Errorf("the card is a PNG; name the output something.png")
	}
	return output, lightTheme, rest, nil
}

// cardFromReport also returns how many agent and model names it left out. A
// log or an import can put any text in those fields
func cardFromReport(rep *report.Report, opts reportOptions, prices *pricing.Table) (card.Card, int) {
	t := rep.Totals
	c := card.Card{
		Tokens:   t.Usage.Total(),
		Cost:     t.Cost,
		HideCost: opts.noCost,
		Sessions: t.Sessions,
	}
	if c.Tokens > 0 {
		c.CacheRead = float64(t.Usage.CacheRead) / float64(c.Tokens)
	}
	c.From, c.To = cardWindow(rep, opts.filter)
	for _, b := range rep.Series {
		// undated usage has no day
		date, err := time.Parse("2006-01-02", b.Key)
		if err != nil {
			continue
		}
		d := card.Day{Date: date, Tokens: b.Usage.Total()}
		var most int64
		for _, part := range b.Breakdown {
			if n := part.Usage.Total(); n > most {
				most = n
				d.Agent, _ = ingest.CatalogName(part.Key)
			}
		}
		c.Days = append(c.Days, d)
	}
	var hiddenAgents, hiddenModels int
	c.Agents, c.OtherAgents, hiddenAgents = cardShares(rep.ByAgent, ingest.CatalogName, false)
	c.Models, c.OtherModels, hiddenModels = cardShares(rep.ByModel, prices.PublicName, !opts.noCost)
	return c, hiddenAgents + hiddenModels
}

func cardShares(rows []report.Bucket, publicName func(string) (string, bool), byCost bool) (named []card.Share, other card.Share, hidden int) {
	sums := map[string]card.Share{}
	add := func(s card.Share, b report.Bucket) card.Share {
		s.Unpriced = (s.Calls == 0 || s.Unpriced) && b.Unpriced == b.Turns
		s.Tokens = model.AddTokens(s.Tokens, b.Usage.Total())
		s.Cost += b.Cost
		s.Calls += b.Turns
		return s
	}
	for _, b := range rows {
		name, ok := publicName(b.Key)
		if !ok {
			other = add(other, b)
			hidden++
			continue
		}
		s := add(sums[name], b)
		s.Name = name
		if s.Agent == "" {
			s.Agent, _ = ingest.CatalogName(dominantAgent(b.CostByAgent))
		}
		sums[name] = s
	}
	for _, s := range sums {
		if s.Tokens > 0 {
			named = append(named, s)
		}
	}
	slices.SortFunc(named, func(a, b card.Share) int {
		order := cmp.Or(cmp.Compare(b.Tokens, a.Tokens), strings.Compare(a.Name, b.Name))
		if byCost {
			return cmp.Or(cmp.Compare(b.Cost, a.Cost), order)
		}
		return order
	})
	return named, other, hidden
}

// cardWindow is the period asked for, or the days with usage when a side of it
// is open. Both are zero when nothing has a date
func cardWindow(rep *report.Report, f report.Filter) (from, to time.Time) {
	last := rep.WindowTo
	if f.From != "" || f.To != "" {
		last = max(last, time.Now().Format("2006-01-02"))
	}
	if f.To != "" {
		last = min(last, f.To)
	}
	from, err1 := time.Parse("2006-01-02", cmp.Or(f.From, rep.WindowFrom))
	to, err2 := time.Parse("2006-01-02", last)
	if err1 != nil || err2 != nil {
		return time.Time{}, time.Time{}
	}
	return from, to
}
