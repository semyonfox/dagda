package cli

import (
	"cmp"
	"fmt"
	"io"
	"path"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/plans"
	"github.com/semyonfox/dagda/engine/internal/report"
)

// planCharges prorates subscriptions over the matched usage window.
func planCharges(cfg plans.Config, rep *report.Report, agents []string) []plans.Charge {
	if cfg.Empty() || rep.WindowFrom == "" {
		return nil
	}
	from, err1 := time.ParseInLocation("2006-01-02", rep.WindowFrom, time.Local)
	to, err2 := time.ParseInLocation("2006-01-02", rep.WindowTo, time.Local)
	if err1 != nil || err2 != nil {
		return nil
	}
	return cfg.ChargesFor(from, to, agents)
}

// chargeNote names the plans and the period they were prorated over.
func chargeNote(charges []plans.Charge) string {
	parts := make([]string, 0, len(charges))
	days := 0
	for _, c := range charges {
		parts = append(parts, fmt.Sprintf("%s %s", c.Name, money(c.USD)))
		if c.Days > days {
			days = c.Days
		}
	}
	return strings.Join(parts, " + ") + " · " + plural(days, "day")
}

func render(w io.Writer, cmd string, rep *report.Report, limit int, color, verbose, compact bool, charges []plans.Charge) {
	th := theme{on: color}
	// Full counts with separators by default. They are what every other usage
	// tool prints, and an exact figure is what someone reconciling against a
	// bill actually needs; --compact trades that for a narrower table.
	fmtNum := func(n int64) string { return group(fmt.Sprintf("%d", n)) }
	if compact {
		fmtNum = tokens
	}

	rows := rep.Series
	label, colMax := "DATE", 0
	switch cmd {
	case "session":
		rows, label, colMax = rep.Sessions, "SESSION", 26
	case "model":
		rows, label, colMax = rep.ByModel, "MODEL", 32
	case "project":
		// Project labels are already the shortest unique suffixes. Do not cap
		// them here: left truncation could erase the segment that distinguished
		// two otherwise identical project names.
		rows, label = rep.ByProject, "PROJECT"
	}
	if len(rows) == 0 {
		noMatch(w, th, rep.RecordedPayments)
		return
	}

	truncated := 0
	if limit > 0 && len(rows) > limit {
		truncated = len(rows) - limit
		rows = rows[:limit]
	}

	section(w, th, title(cmd, rep))

	// One column per grouping level, rather than indentation alone: with the
	// level in its own column the eye can scan a single agent down the page,
	// which is not possible when the only cue is how far a label is inset.
	cols := []column{{title: label, align: alignLeft, max: colMax}}
	if cmd == "model" {
		cols[0].shorten = shortModelName
	}
	// when a model was in use is the model report's own question
	showDates := cmd == "model"
	if showDates {
		cols = append(cols, column{title: "FIRST USED", align: alignLeft}, column{title: "LAST USED", align: alignLeft})
	}
	for _, d := range rep.GroupBy {
		col := column{title: d.Title(), align: alignLeft, max: 28}
		if d == report.DimModel {
			col.shorten = shortModelName
		}
		if d == report.DimProject {
			// As above, a rendered project label must remain distinguishable.
			col.max = 0
		}
		cols = append(cols, col)
	}
	// Which models produced a row is the first thing anyone asks of a usage
	// table, so it is shown by default rather than hidden behind a flag. It is
	// dropped only where it would duplicate a column already present: when
	// models are themselves a grouping level, or when the rows ARE models.
	nDims := len(rep.GroupBy)
	// A flat project table is a ranked overview. Listing every model as a
	// multi-line cell turns it back into the wall of detail the view avoids;
	// --group-by model or --breakdown provides that attribution on demand.
	showModels := !slices.Contains(rep.GroupBy, report.DimModel) && cmd != "model" && !(cmd == "project" && nDims == 0)
	if showModels {
		cols = append(cols, column{title: "MODELS", align: alignLeft, max: 30, shorten: shortModelName})
	}
	cols = append(cols,
		column{title: "INPUT", align: alignRight},
		column{title: "OUTPUT", align: alignRight},
		column{title: "CACHE W", align: alignRight},
		column{title: "CACHE R", align: alignRight},
		column{title: "TOTAL", align: alignRight},
		column{title: "COST", align: alignRight},
	)
	t := newTable(th, cols...)

	for i, r := range rows {
		// Blank line between groups, but only when a group spans several lines;
		// separating single-line rows would just double the report's length.
		spaced := i > 0 && nDims > 0 && len(r.Breakdown) > 0
		emitGroup(t, th, r, rowLabel(cmd, r), 0, nDims, showModels, showDates, fmtNum, spaced)
	}
	// A closing total, so a truncated or filtered view still shows what the rows
	// on screen add up to.
	if len(rows) > 1 {
		var tot report.Bucket
		for _, r := range rows {
			tot.Usage.Add(r.Usage)
			tot.Cost += r.Cost
			tot.Turns += r.Turns
			tot.Unpriced += r.Unpriced
		}
		cells := []cell{styled("Total", th.strong)}
		if showDates {
			cells = append(cells, plain(""), plain(""))
		}
		for i := 0; i < nDims; i++ {
			cells = append(cells, plain(""))
		}
		if showModels {
			cells = append(cells, plain(""))
		}
		cells = append(cells, numbers(th, tot.Usage, tot.Cost, fmtNum, th.strong)...)
		markUnpriced(th, cells, tot)
		t.addRuled(cells...)
	}
	t.render(w)

	summary(w, th, rep, truncated, verbose, charges)
}

// emitGroup writes one bucket and, recursively, its nested breakdown. depth is
// which grouping column this bucket's key belongs in.
func emitGroup(t *table, th theme, b report.Bucket, topLabel string, depth, nDims int, showModels, showDates bool, fmtNum func(int64) string, spaced bool) {
	cells := make([]cell, 0, nDims+8)

	// Leading label column: only the top-level row carries it.
	if depth == 0 {
		// The group's own row is its heading, so it carries the emphasis and the
		// detail rows beneath stay quiet.
		cells = append(cells, styled(topLabel, th.strong))
	} else {
		cells = append(cells, plain(""))
	}
	if showDates {
		cells = append(cells, styled(cmp.Or(b.FirstUsed, "—"), th.dim), styled(cmp.Or(b.LastUsed, "—"), th.dim))
	}
	for i := 0; i < nDims; i++ {
		switch {
		case depth == 0 && i == 0:
			// The top row summarises every group beneath it.
			cells = append(cells, styled("All", th.dim))
		case i == depth-1:
			key := b.Key
			if b.Label != "" {
				key = b.Label
			}
			cells = append(cells, styled("- "+key, th.label))
		default:
			cells = append(cells, plain(""))
		}
	}
	if showModels {
		// Models are listed in-cell on the deepest row, where they describe
		// exactly the usage on that line.
		if depth == nDims && len(b.Models) > 0 {
			lines := make([]string, 0, len(b.Models))
			for _, m := range b.Models {
				lines = append(lines, "- "+m)
			}
			cells = append(cells, multi(lines, th.dim))
		} else {
			cells = append(cells, plain(""))
		}
	}
	costStyle := th.money
	if depth == 0 {
		costStyle = func(s string) string { return th.strong(th.money(s)) }
	}
	cells = append(cells, numbers(th, b.Usage, b.Cost, fmtNum, costStyle)...)
	markUnpriced(th, cells, b)
	if spaced {
		t.addGroup(cells...)
	} else {
		t.add(cells...)
	}

	for _, sub := range b.Breakdown {
		emitGroup(t, th, sub, "", depth+1, nDims, showModels, showDates, fmtNum, false)
	}
}

// shortModelName fits a model id into a narrow column by dropping what every
// reader already knows: a route prefix such as `anthropic/`, then the
// `claude-` vendor name. The family and version are the identifier, so
// `claude-opus-4-5-20251101` keeps `opus-4-5` rather than `claude-opus-4…`.
// A leading "- " list marker survives.
func shortModelName(s string) string {
	marker, name := "", s
	if rest, ok := strings.CutPrefix(s, "- "); ok {
		marker, name = "- ", rest
	}
	if i := strings.LastIndex(name, "/"); i >= 0 && i < len(name)-1 {
		name = name[i+1:]
	}
	if rest, ok := strings.CutPrefix(name, "claude-"); ok && rest != "" {
		name = rest
	}
	return marker + name
}

// markUnpriced replaces the cost cell of a row with no rate for any of its
// turns, where $0.00 would read as free.
func markUnpriced(th theme, cells []cell, b report.Bucket) {
	if b.Turns > 0 && b.Unpriced == b.Turns {
		cells[len(cells)-1] = styled("unpriced", th.warn)
	}
}

// numbers renders the six figure columns.
func numbers(th theme, u model.Usage, cost float64, fmtNum func(int64) string, costStyle func(string) string) []cell {
	return []cell{
		num(th, u.Input, fmtNum), num(th, u.Output, fmtNum),
		num(th, u.CacheWrite, fmtNum), num(th, u.CacheRead, fmtNum),
		num(th, u.Total(), fmtNum),
		styled(money(cost), costStyle),
	}
}

// plural renders a count with a correctly inflected noun.
func plural(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// noMatch is the one empty-result message, shared by every report view.
func noMatch(w io.Writer, th theme, paid *plans.PaymentSummary) {
	io.WriteString(w, "\n  "+th.dim("No usage matched those filters.")+"\n\n")
	if rows := paymentRows(th, paid); len(rows) > 0 {
		fields(w, th, rows)
		io.WriteString(w, "\n")
	}
}

func title(cmd string, rep *report.Report) string {
	switch cmd {
	case "session":
		return "Usage by session"
	case "model":
		return "Usage by model"
	case "project":
		return "Usage by project"
	case "weekly":
		return "Usage by week"
	case "monthly":
		return "Usage by month"
	default:
		return "Usage by day"
	}
}

// num renders a token count, dimming zeros so the eye skips them.
func num(th theme, n int64, fmtNum func(int64) string) cell {
	if n == 0 {
		return styled("—", th.dim)
	}
	return plain(fmtNum(n))
}

func summary(w io.Writer, th theme, rep *report.Report, truncated int, verbose bool, charges []plans.Charge) {
	t := rep.Totals

	section(w, th, "Summary")
	turnLabel := "Turns"
	if t.AggregateRecords > 0 {
		turnLabel = "Usage records"
	}
	rows := []fieldRow{
		{label: "Total cost", value: th.strong(th.money(money(t.Cost))), note: "at API list rates"},
		{label: turnLabel, value: humanInt(t.Turns), note: fmt.Sprintf("across %s sessions", humanInt(t.Sessions))},
		{label: "Tokens", value: tokens(t.Usage.Total()), note: tokenMix(t)},
	}
	// How the list price was actually paid for. The figure never changes; this
	// says which part of it a flat subscription already covered.
	for _, k := range []string{"api", "subscription", "local"} {
		if v, ok := t.CostByBilling[k]; ok && v > 0 {
			rows = append(rows, fieldRow{
				label: billingLabel(k), value: th.money(money(v)), note: billingNote(k), sub: true,
			})
		}
	}
	// What the user actually pays. List price is the comparable unit, but it is
	// not a bill; when the plans file says what the flat subscriptions cost,
	// show that and the ratio between them.
	if len(charges) > 0 {
		paid := plans.Total(charges)
		rows = append(rows,
			fieldRow{label: "Configured plan cost", value: th.strong(th.money(money(paid))), note: chargeNote(charges)})
		if paid > 0 && t.Cost > 0 {
			rows = append(rows, fieldRow{
				label: "List value / plan cost", value: fmt.Sprintf("%.0fx", t.Cost/paid),
				note: "comparison, not measured savings", sub: true,
			})
		}
	}

	fields(w, th, append(rows, paymentRows(th, rep.RecordedPayments)...))

	// Caveats sit directly under the figures they qualify rather than in their
	// own section: a heading plus its blank lines cost more screen than the one
	// or two short lines it introduces.
	blank := false
	note := func(marker func(string) string, glyph, text string) {
		if !blank {
			io.WriteString(w, "\n")
			blank = true
		}
		io.WriteString(w, "    "+marker(glyph)+"  "+text+"\n")
	}

	// A warning means money is missing from the total and cannot be inferred
	// from anything else on screen. Nothing else earns a `!`.
	if t.UnpricedTurns > 0 {
		noun := "turn"
		if t.AggregateRecords > 0 {
			noun = "record"
		}
		note(th.warn, "!", fmt.Sprintf("%s unpriced; cost excluded — %s",
			plural(t.UnpricedTurns, noun), strings.Join(truncateList(t.UnpricedModels, 3), ", ")))
	}
	if t.AggregateRecords > 0 {
		note(th.warn, "!", fmt.Sprintf("%s aggregate records (%s tokens): dates and costs approximate; per-call logs incomplete or ambiguous", humanInt(t.AggregateRecords), tokens(t.AggregateTokens)))
	}
	if len(rep.ExcludedOverlaps) > 0 {
		note(th.warn, "!", fmt.Sprintf("%d overlapping runtime records excluded; native executor history counted. Mixed history may be incomplete; inspect excluded_overlaps in --json or select the wrapper alone", len(rep.ExcludedOverlaps)))
	}
	if t.Usage.Unclassified > 0 {
		note(th.warn, "!", fmt.Sprintf("%s measured tokens lack an input/output/cache split; cost excluded", tokens(t.Usage.Unclassified)))
	}
	for _, reason := range t.UnpricedReasons {
		note(th.warn, "!", terminalLabel(reason))
	}
	creditAgents := make([]string, 0, len(t.CreditsByAgent))
	for agent := range t.CreditsByAgent {
		creditAgents = append(creditAgents, agent)
	}
	sort.Strings(creditAgents)
	for _, agent := range creditAgents {
		note(th.dim, "·", fmt.Sprintf("%s: %g reported credits (separate from tokens and USD)", chartLabel(agent), t.CreditsByAgent[agent]))
	}
	if t.HeuristicRecords > 0 {
		note(th.warn, "!", fmt.Sprintf("%s legacy records use timing-based replay detection", humanInt(t.HeuristicRecords)))
	}
	if truncated > 0 {
		note(th.dim, "·", th.dim(fmt.Sprintf("%s more rows — raise --limit", humanInt(truncated))))
	}
	if rep.ImportedUnkeyed > 0 {
		note(th.warn, "!", fmt.Sprintf("%s imported records have no identity, so a copy also counted here can't be dropped", humanInt(rep.ImportedUnkeyed)))
	}
	note(th.dim, "·", th.dim(ratesLine(rep)))

	// Diagnostics: true, but never actionable. They belong behind a flag rather
	// than in front of someone checking what they spent.
	if verbose {
		if rep.Duplicates > 0 {
			note(th.dim, "·", th.dim(fmt.Sprintf("%s replayed calls dropped as duplicates", humanInt(rep.Duplicates))))
		}
		if rep.ImportedDuplicates > 0 {
			note(th.dim, "·", th.dim(fmt.Sprintf("%s imported calls dropped as already counted", humanInt(rep.ImportedDuplicates))))
		}
		note(th.dim, "·", th.dim(fmt.Sprintf("%s turns scanned, %s matched the filters",
			humanInt(rep.ScannedTurns), humanInt(rep.MatchedTurns))))
	}
	io.WriteString(w, "\n")
}

func paymentRows(th theme, paid *plans.PaymentSummary) []fieldRow {
	if paid == nil {
		return nil
	}
	period := "all recorded payment dates"
	if paid.From != "" || paid.To != "" {
		period = "requested payment dates"
	}
	var rows []fieldRow
	for _, total := range paid.Totals {
		rows = append(rows, fieldRow{
			label: "Recorded payments (" + total.Currency + ")",
			value: th.strong(minorMoney(total.Currency, total.AmountMinor)),
			note:  plural(total.Payments, "payment") + " · " + period,
		})
		for _, provider := range paid.ByProvider {
			if provider.Currency == total.Currency {
				rows = append(rows, fieldRow{
					label: terminalLabel(provider.Provider),
					value: minorMoney(provider.Currency, provider.AmountMinor),
					sub:   true,
				})
			}
		}
	}
	return rows
}

func terminalLabel(label string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, label)
}

func minorMoney(currency string, amount int64) string {
	whole, fraction := amount/100, amount%100
	if fraction < 0 {
		fraction = -fraction
	}
	if amount < 0 && whole == 0 {
		return fmt.Sprintf("%s -0.%02d", currency, fraction)
	}
	return fmt.Sprintf("%s %d.%02d", currency, whole, fraction)
}

// ratesLine dates the prices and, when it matters, says how much of the total
// was priced with a rate we only learned after the fact.
//
// Deliberately one dim clause rather than a warning: for a backlog older than
// the price history this covers nearly everything, and a `!` that fires on
// every run is one nobody reads.
func ratesLine(rep *report.Report) string {
	line := "rates " + rep.PricingDate.String()
	if rep.Totals.Cost > 0 && rep.Totals.StaleRatedCost > 0 {
		pct := rep.Totals.StaleRatedCost / rep.Totals.Cost * 100
		if pct >= 1 {
			line += fmt.Sprintf(" · %.0f%% of cost predates our price history", pct)
		}
	}
	return line
}

func billingLabel(k string) string {
	switch k {
	case "subscription":
		return "of which subscription"
	case "local":
		return "of which local"
	default:
		return "of which metered API"
	}
}

func billingNote(k string) string {
	switch k {
	case "subscription":
		return "covered by a flat plan — not a bill"
	case "local":
		return "ran on your hardware — cloud equivalent"
	default:
		return "approximates your actual bill"
	}
}

// tokenMix summarises where the tokens went, since cache reads dominate agent
// workloads and that is not obvious from a single total.
func tokenMix(t report.Totals) string {
	total := t.Usage.Total()
	if total == 0 {
		return ""
	}
	pct := func(n int64) string {
		p := float64(n) / float64(total) * 100
		if p > 0 && p < 1 {
			return "<1%"
		}
		return fmt.Sprintf("%.0f%%", p)
	}
	return fmt.Sprintf("cache read %s · cache write %s · input %s · output %s",
		pct(t.Usage.CacheRead), pct(t.Usage.CacheWrite), pct(t.Usage.Input), pct(t.Usage.Output))
}

// rowLabel shortens keys that would otherwise dominate the table.
func rowLabel(cmd string, b report.Bucket) string {
	key := b.Key
	switch cmd {
	case "session":
		// "agent:uuid" -> "agent  uuid-prefix"
		if i := strings.IndexByte(key, ':'); i > 0 {
			agent, id := key[:i], key[i+1:]
			if len(id) > 8 {
				id = id[:8]
			}
			return fmt.Sprintf("%-9s %s", agent, id)
		}
	case "project":
		if b.Label != "" {
			return b.Label
		}
		if key == "(unknown)" {
			return key
		}
		return path.Base(strings.ReplaceAll(key, `\`, "/"))
	}
	return key
}

func truncateList(items []string, n int) []string {
	if len(items) <= n {
		return items
	}
	out := append([]string{}, items[:n]...)
	return append(out, fmt.Sprintf("and %d more", len(items)-n))
}

// tokens renders a count compactly with a fixed one-decimal form, so the
// figures in a column share a decimal position and can be compared by eye.
func tokens(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.2fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// money renders USD with enough precision to stay useful at both ends of the
// range: sub-cent calls still show a figure, four-digit totals stay readable.
func money(v float64) string {
	switch {
	case v == 0:
		return "$0.00"
	case v < 0.01:
		return fmt.Sprintf("$%.4f", v)
	case v < 1000:
		return fmt.Sprintf("$%.2f", v)
	default:
		return "$" + humanFloat(v)
	}
}

func humanFloat(v float64) string {
	s := fmt.Sprintf("%.2f", v)
	dot := strings.IndexByte(s, '.')
	return group(s[:dot]) + s[dot:]
}

func humanInt(n int) string { return group(fmt.Sprintf("%d", n)) }

// group inserts thousands separators.
func group(s string) string {
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}
