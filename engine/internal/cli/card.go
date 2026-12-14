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
	"time"

	"github.com/semyonfox/dagda/engine/internal/card"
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
		if errors.Is(err, errNoSources) {
			err = errors.New(errNoLogs)
		}
		fmt.Fprintf(os.Stderr, "dagda: %v\n", err)
		return 1
	}
	rep := report.BuildWithProjectLineage(data.res.Turns, data.tbl, opts.filter, report.Daily, data.res.Duplicates, nil, data.lineage)
	progress.Stop()
	for _, e := range data.warnings(data.res) {
		fmt.Fprintf(os.Stderr, "dagda: warning: %v\n", e)
	}
	printFilterMatches(rep.FilterMatches)
	if rep.MatchedTurns == 0 {
		fmt.Fprintln(os.Stderr, "dagda: no usage matched those filters")
		return 1
	}
	c := cardFromReport(rep, opts.noCost)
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
	if err != nil {
		fmt.Fprintf(os.Stderr, "dagda: %v\n", err)
		return 1
	}
	fmt.Fprintln(os.Stderr, "dagda: wrote "+output)
	return 0
}

// cardFlags takes the card's own flags out before the report flags are parsed
func cardFlags(args []string) (output string, lightTheme bool, rest []string, err error) {
	output = "dagda-card.png"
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

func cardFromReport(rep *report.Report, hideCost bool) card.Card {
	t := rep.Totals
	c := card.Card{
		Title:    "Coding agent usage",
		Period:   cardPeriod(rep.WindowFrom, rep.WindowTo),
		Tokens:   t.Usage.Total(),
		Cost:     t.Cost,
		Sessions: t.Sessions,
		Calls:    t.Turns,
		HideCost: hideCost,
	}
	if total := t.Usage.Total(); total > 0 {
		c.CacheRead = float64(t.Usage.CacheRead) / float64(total)
	}
	weight := func(b report.Bucket) float64 {
		if hideCost {
			return float64(b.Usage.Total())
		}
		return b.Cost
	}
	for _, b := range rep.Series {
		if b.Key == "(undated)" {
			continue
		}
		if c.BusiestDay == "" || weight(b) > c.BusiestCost {
			c.BusiestDay, c.BusiestCost = b.Key, weight(b)
		}
	}
	if day, err := time.Parse("2006-01-02", c.BusiestDay); err == nil {
		c.BusiestDay = day.Format("2 Jan")
	}
	toShares := func(rows []report.Bucket) []card.Share {
		out := make([]card.Share, 0, len(rows))
		for _, b := range rows {
			out = append(out, card.Share{Name: terminalLabel(b.Key), Value: b.Cost, Tokens: b.Usage.Total()})
		}
		if hideCost {
			slices.SortStableFunc(out, func(a, b card.Share) int { return cmp.Compare(b.Tokens, a.Tokens) })
		}
		return out
	}
	c.Agents = toShares(rep.ByAgent)
	c.Models = toShares(rep.ByModel)
	return c
}

func cardPeriod(from, to string) string {
	a, err1 := time.Parse("2006-01-02", from)
	b, err2 := time.Parse("2006-01-02", to)
	if err1 != nil || err2 != nil {
		return "all recorded history"
	}
	days := int(b.Sub(a).Hours()/24) + 1
	start := a.Format("2 Jan")
	if a.Year() != b.Year() {
		start = a.Format("2 Jan 2006")
	}
	return fmt.Sprintf("%s – %s · %d days", start, b.Format("2 Jan 2006"), days)
}
