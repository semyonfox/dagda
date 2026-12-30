package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"strconv"
	"sync"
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
		return failed(err)
	}
	defer finishScan(data.res)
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
	printWarnings(data.warnings(data.res))
	printRetained(rep.RetainedRecords)
	printFilterMatches(rep.FilterMatches)
	if opts.asJSON {
		return writeJSON(rep)
	}
	renderTurns(os.Stdout, rep, theme{on: colorEnabled(opts.noColor), hideCost: opts.noCost})
	return 0
}

// encode a bounded batch in parallel and write the blocks in log order
const callsPerBlock = 1024

type callBlock struct {
	buf []byte
	err error
}

// append directly to the block to avoid reflection and a copy per call.
// The JSONL test compares this wire format with report.Call's JSON tags.
func (b *callBlock) encode(rows []report.Call) {
	dst := b.buf[:0]
	for i := range rows {
		c := &rows[i]
		prev := dst
		dst = append(dst, `{"timestamp":"`...)
		dst, b.err = c.Timestamp.AppendText(dst)
		if b.err != nil || math.IsNaN(c.Cost) || math.IsInf(c.Cost, 0) {
			// preserve the encoder error and the preceding complete lines
			_, b.err = json.Marshal(c)
			dst = prev
			break
		}
		dst = callString(append(dst, `","agent":`...), string(c.Agent))
		dst = callString(append(dst, `,"session_id":`...), c.SessionID)
		dst = callString(append(dst, `,"model":`...), c.Model)
		if c.Project != "" {
			dst = callString(append(dst, `,"project":`...), c.Project)
		}
		if c.Branch != "" {
			dst = callString(append(dst, `,"branch":`...), c.Branch)
		}
		u := &c.Usage
		dst = strconv.AppendInt(append(dst, `,"usage":{"input":`...), u.Input, 10)
		dst = strconv.AppendInt(append(dst, `,"output":`...), u.Output, 10)
		dst = strconv.AppendInt(append(dst, `,"cache_read":`...), u.CacheRead, 10)
		dst = strconv.AppendInt(append(dst, `,"cache_write":`...), u.CacheWrite, 10)
		if u.CacheWrite1h != 0 {
			dst = strconv.AppendInt(append(dst, `,"cache_write_1h":`...), u.CacheWrite1h, 10)
		}
		if u.Reasoning != 0 {
			dst = strconv.AppendInt(append(dst, `,"reasoning":`...), u.Reasoning, 10)
		}
		if u.ContextTokens != 0 {
			dst = strconv.AppendInt(append(dst, `,"context_tokens":`...), u.ContextTokens, 10)
		}
		if u.Unclassified != 0 {
			dst = strconv.AppendInt(append(dst, `,"unclassified":`...), u.Unclassified, 10)
		}
		dst = jsontext.AppendFloat(append(dst, `},"cost":`...), c.Cost, 64)
		if c.Billing != "" {
			dst = callString(append(dst, `,"billing":`...), c.Billing)
		}
		if c.Unpriced {
			dst = append(dst, `,"unpriced":true`...)
		}
		if c.Subagent {
			dst = append(dst, `,"subagent":true`...)
		}
		if c.Retained {
			dst = append(dst, `,"retained":true`...)
		}
		dst = append(dst, '}', '\n')
	}
	b.buf = dst
}

// let encoding/json handle escapes, including invalid UTF-8 and HTML
func callString(dst []byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 128 || c == '<' || c == '>' || c == '&' || c < ' ' || c == '"' || c == '\\' {
			buf := bytes.NewBuffer(dst)
			_ = json.NewEncoder(buf).Encode(s)
			return buf.Bytes()[:buf.Len()-1]
		}
	}
	dst = append(dst, '"')
	dst = append(dst, s...)
	return append(dst, '"')
}

func writeCallBlocks(w io.Writer, blocks []callBlock, calls []report.Call) error {
	n := (len(calls) + callsPerBlock - 1) / callsPerBlock
	var wg sync.WaitGroup
	for i := range n {
		rows := calls[i*len(calls)/n : (i+1)*len(calls)/n]
		if i+1 == n {
			blocks[i].encode(rows)
		} else {
			wg.Go(func() { blocks[i].encode(rows) })
		}
	}
	wg.Wait()
	for i := range n {
		b := &blocks[i]
		if n, err := w.Write(b.buf); err != nil {
			return err
		} else if n < len(b.buf) {
			return io.ErrShortWrite
		}
		if b.err != nil {
			return b.err
		}
	}
	return nil
}

func writeCalls(data *collected, opts reportOptions) int {
	printWarnings(data.warnings(data.res))
	blocks := make([]callBlock, min(runtime.GOMAXPROCS(0), 8))
	calls := make([]report.Call, 0, min(len(blocks)*callsPerBlock, len(data.res.Turns)))
	// a single session name or path can be much longer than a usual row
	textLimit := len(blocks) * (64 << 10)
	text := 0
	var err error
	retained := 0
	matches := report.Calls(data.res.Turns, data.tbl, opts.filter, data.lineage, func(c report.Call) {
		if c.Retained {
			retained++
		}
		if err == nil {
			calls = append(calls, c)
			text += len(c.Agent) + len(c.SessionID) + len(c.Model) + len(c.Project) + len(c.Branch) + len(c.Billing)
			if len(calls) == cap(calls) || text >= textLimit {
				text = 0
				err = writeCallBlocks(os.Stdout, blocks, calls)
				calls = calls[:0]
			}
		}
	})
	printRetained(retained)
	printFilterMatches(matches)
	if err == nil && len(calls) > 0 {
		err = writeCallBlocks(os.Stdout, blocks, calls)
	}
	if err != nil {
		return failed(err)
	}
	return 0
}

func sendCalls(ctx context.Context, data *collected, opts reportOptions) int {
	exp, err := otlp.New(opts.otlp, version())
	if err != nil {
		fmt.Fprintf(os.Stderr, "dagda: %v\n", err)
		return 2
	}
	printWarnings(data.warnings(data.res))
	var sendErr error
	retained := 0
	matches := report.Calls(data.res.Turns, data.tbl, opts.filter, data.lineage, func(c report.Call) {
		if c.Retained {
			retained++
		}
		if sendErr == nil {
			sendErr = exp.Add(ctx, c)
		}
	})
	printRetained(retained)
	printFilterMatches(matches)
	if sendErr == nil {
		sendErr = exp.Flush(ctx)
	}
	if exp.Rejected > 0 {
		msg := fmt.Sprintf("dagda: the collector rejected %s calls", humanInt(exp.Rejected))
		if exp.RejectReason != "" {
			msg += ": " + exp.RejectReason
		}
		fmt.Fprintln(os.Stderr, msg)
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
	if exp.Rejected > 0 {
		return 1
	}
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
