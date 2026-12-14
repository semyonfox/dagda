package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/semyonfox/dagda/engine/internal/otlp"
	"github.com/semyonfox/dagda/engine/internal/report"
)

func cmdTurns(args []string) int {
	opts, err := parseReportOptions("turns", args)
	if err == flag.ErrHelp {
		printHelp("turns")
		return 0
	}
	if err != nil {
		return commandError("turns", err)
	}
	progress := startProgress(os.Stderr, progressEnabled(opts.asJSON || opts.plainOutput), "Checking for updated prices...")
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
	if opts.jsonl {
		progress.Stop()
		return writeCalls(data, opts)
	}
	if opts.otlp != "" {
		progress.Update("Sending calls...")
		code := sendCalls(ctx, data, opts)
		progress.Stop()
		return code
	}
	progress.Update("Comparing calls...")
	rep := report.Turns(data.res.Turns, data.tbl, opts.filter, data.lineage, opts.limit)
	progress.Stop()
	for _, e := range data.warnings(data.res) {
		fmt.Fprintf(os.Stderr, "dagda: warning: %v\n", e)
	}
	printFilterMatches(rep.FilterMatches)
	if opts.asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintf(os.Stderr, "dagda: %v\n", err)
			return 1
		}
		return 0
	}
	renderTurns(os.Stdout, rep, theme{on: colorEnabled(opts.noColor), hideCost: opts.noCost})
	return 0
}

func writeCalls(data *collected, opts reportOptions) int {
	for _, e := range data.warnings(data.res) {
		fmt.Fprintf(os.Stderr, "dagda: warning: %v\n", e)
	}
	w := bufio.NewWriter(os.Stdout)
	enc := json.NewEncoder(w)
	var encErr error
	matches := report.Calls(data.res.Turns, data.tbl, opts.filter, data.lineage, func(c report.Call) {
		if encErr == nil {
			encErr = enc.Encode(c)
		}
	})
	printFilterMatches(matches)
	if encErr == nil {
		encErr = w.Flush()
	}
	if encErr != nil {
		fmt.Fprintf(os.Stderr, "dagda: %v\n", encErr)
		return 1
	}
	return 0
}

func sendCalls(ctx context.Context, data *collected, opts reportOptions) int {
	exp, err := otlp.New(opts.otlp, version())
	if err != nil {
		fmt.Fprintf(os.Stderr, "dagda: %v\n", err)
		return 2
	}
	for _, e := range data.warnings(data.res) {
		fmt.Fprintf(os.Stderr, "dagda: warning: %v\n", e)
	}
	var sendErr error
	matches := report.Calls(data.res.Turns, data.tbl, opts.filter, data.lineage, func(c report.Call) {
		if sendErr == nil {
			sendErr = exp.Add(ctx, c)
		}
	})
	printFilterMatches(matches)
	if sendErr == nil {
		sendErr = exp.Flush(ctx)
	}
	if sendErr != nil {
		fmt.Fprintf(os.Stderr, "dagda: %v (%s sent before it)\n", sendErr, humanInt(exp.Sent))
		return 1
	}
	msg := fmt.Sprintf("dagda: sent %s calls to %s", humanInt(exp.Sent), opts.otlp)
	if exp.Undated > 0 {
		msg += fmt.Sprintf("; %s undated calls left out", humanInt(exp.Undated))
	}
	fmt.Fprintln(os.Stderr, msg)
	return 0
}

func renderTurns(w io.Writer, rep *report.TurnReport, th theme) {
	if rep.MatchedTurns == 0 {
		noMatch(w, th, nil)
		return
	}
	section(w, th, "Most expensive calls")
	t := newTable(th, turnColumns(th, column{title: "PROMPT", align: alignRight}, column{title: "OUTPUT", align: alignRight}, column{title: "COST", align: alignRight})...)
	for _, r := range rep.Expensive {
		cells := append(turnCells(th, r), plain(tokens(prompt(r))), plain(tokens(r.Usage.Output)))
		if !th.hideCost {
			cells = append(cells, styled(money(r.Cost), th.money))
		}
		t.add(cells...)
	}
	t.render(w)

	section(w, th, "Cache misses")
	if rep.MissCount == 0 {
		io.WriteString(w, "  "+th.dim("None: every long session kept reading its prompt back from cache.")+"\n\n")
		return
	}
	t = newTable(th, turnColumns(th, column{title: "IDLE", align: alignRight}, column{title: "RE-SENT", align: alignRight}, column{title: "EXTRA", align: alignRight})...)
	for _, m := range rep.CacheMisses {
		cells := append(turnCells(th, m.TurnRow), plain(idle(m.IdleSeconds)), plain(tokens(m.Resent)))
		if !th.hideCost {
			cells = append(cells, styled(money(m.ExtraCost), th.money))
		}
		t.add(cells...)
	}
	t.render(w)
	io.WriteString(w, "\n")
	summary := fmt.Sprintf("%s calls sent most of their previous prompt again instead of reading it from cache", humanInt(rep.MissCount))
	if !th.hideCost {
		summary += fmt.Sprintf(", %s above cache-read rates", money(rep.MissExtraCost))
	}
	io.WriteString(w, "    "+summary+"\n")
	io.WriteString(w, "    "+th.dim("· a cache usually expires after 5 minutes idle; rates "+rep.PricingUpdated.String())+"\n\n")
}

func turnColumns(th theme, extra ...column) []column {
	cols := []column{
		{title: "WHEN", align: alignLeft},
		{title: "AGENT", align: alignLeft, max: 12},
		{title: "SESSION", align: alignLeft},
		{title: "MODEL", align: alignLeft, max: 28, shorten: shortModelName},
	}
	if th.hideCost {
		extra = extra[:len(extra)-1]
	}
	return append(cols, extra...)
}

func turnCells(th theme, r report.TurnRow) []cell {
	id := r.SessionID
	if len(id) > 8 {
		id = id[:8]
	}
	return []cell{
		styled(r.Timestamp.Local().Format("2006-01-02 15:04"), th.dim),
		plain(terminalLabel(string(r.Agent))),
		plain(terminalLabel(id)),
		plain(terminalLabel(r.Model)),
	}
}

func prompt(r report.TurnRow) int64 { return r.Usage.Input + r.Usage.CacheRead + r.Usage.CacheWrite }

func idle(seconds int64) string {
	d := time.Duration(seconds) * time.Second
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", seconds)
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%.1fh", d.Hours())
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}
