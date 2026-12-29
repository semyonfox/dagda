package cli

import (
	"io"
	"strings"
)

type align uint8

const (
	alignLeft align = iota
	alignRight
)

type column struct {
	title string
	align align
	max   int
	// shorten, when set, gets a line that does not fit before truncation does,
	// so a column can drop its least useful part instead of its last characters
	shorten func(string) string
	middle  bool
}

type cell struct {
	text  string
	lines []string
	style func(string) string
}

func plain(s string) cell { return cell{text: s} }

func styled(s string, f func(string) string) cell { return cell{text: s, style: f} }

func multi(lines []string, f func(string) string) cell {
	if len(lines) == 0 {
		return cell{}
	}
	return cell{text: lines[0], lines: lines, style: f}
}

func (c cell) height() int {
	if len(c.lines) == 0 {
		return 1
	}
	return len(c.lines)
}

func (c cell) lineAt(n int) string {
	if len(c.lines) == 0 {
		if n == 0 {
			return c.text
		}
		return ""
	}
	if n < len(c.lines) {
		return c.lines[n]
	}
	return ""
}

type row struct {
	cells  []cell
	rule   bool
	spacer bool
}

type table struct {
	cols   []column
	rows   []row
	th     theme
	indent string
}

func newTable(th theme, cols ...column) *table {
	return &table{cols: cols, th: th, indent: "  "}
}

func (t *table) add(cells ...cell) { t.rows = append(t.rows, row{cells: cells}) }

func (t *table) addRuled(cells ...cell) { t.rows = append(t.rows, row{cells: cells, rule: true}) }

func (t *table) addGroup(cells ...cell) { t.rows = append(t.rows, row{cells: cells, spacer: true}) }

func (t *table) widths() []int {
	w := make([]int, len(t.cols))
	for i, c := range t.cols {
		w[i] = displayWidth(c.title)
	}
	for _, r := range t.rows {
		for i, c := range r.cells {
			if i >= len(w) {
				break
			}
			n := 0
			for k := 0; k < c.height(); k++ {
				if x := displayWidth(c.lineAt(k)); x > n {
					n = x
				}
			}
			if t.cols[i].max > 0 && n > t.cols[i].max {
				n = t.cols[i].max
			}
			if n > w[i] {
				w[i] = n
			}
		}
	}
	return w
}

const colGap = "   "

// minTextWidth is the narrowest a text column is squeezed to. Below this a
// label is no longer recognisable, so past it the table wraps instead.
const minTextWidth = 12

func (t *table) fit(w []int, width int) {
	total := len(colGap) * (len(w) - 1)
	for _, n := range w {
		total += n
	}
	for total > width {
		widest := -1
		for i, c := range t.cols {
			floor := max(minTextWidth, displayWidth(c.title))
			if c.align == alignLeft && w[i] > floor && (widest < 0 || w[i] > w[widest]) {
				widest = i
			}
		}
		if widest < 0 {
			return
		}
		w[widest]--
		total--
	}
}

func (t *table) render(out io.Writer) {
	if len(t.rows) == 0 {
		return
	}
	w := t.widths()
	if width := outputWidth(out); width > 0 {
		// Leave the last cell free: some terminals wrap a line that exactly
		// fills the row.
		t.fit(w, width-1-displayWidth(t.indent))
	}

	var head strings.Builder
	for i, c := range t.cols {
		if i > 0 {
			head.WriteString(colGap)
		}
		head.WriteString(pad(c.title, w[i], c.align == alignRight))
	}
	io.WriteString(out, t.indent+t.th.head(strings.TrimRight(head.String(), " "))+"\n")
	t.writeRule(out, w)

	for _, r := range t.rows {
		if r.spacer {
			io.WriteString(out, "\n")
		}
		if r.rule {
			t.writeRule(out, w)
		}
		height := 1
		for _, c := range r.cells {
			if h := c.height(); h > height {
				height = h
			}
		}
		for ln := 0; ln < height; ln++ {
			t.writeLine(out, w, r, ln)
		}
	}
	t.writeRule(out, w)
}

func (t *table) writeLine(out io.Writer, w []int, r row, ln int) {
	var line strings.Builder
	for i, col := range t.cols {
		if i > 0 {
			line.WriteString(colGap)
		}
		var c cell
		if i < len(r.cells) {
			c = r.cells[i]
		}
		text := c.lineAt(ln)
		if col.shorten != nil && displayWidth(text) > w[i] {
			text = col.shorten(text)
		}
		if col.middle {
			text = truncateMiddle(text, w[i])
		} else {
			text = truncate(text, w[i])
		}

		// Pad the plain text, then style — never the other way round, or the
		// escape sequences would be counted as visible width.
		padded := pad(text, w[i], col.align == alignRight)
		if c.style != nil && strings.TrimSpace(padded) != "" {
			lead := len(padded) - len(strings.TrimLeft(padded, " "))
			trail := len(padded) - len(strings.TrimRight(padded, " "))
			padded = padded[:lead] + c.style(strings.TrimSpace(padded)) + repeat(" ", trail)
		}
		line.WriteString(padded)
	}
	io.WriteString(out, strings.TrimRight(t.indent+line.String(), " ")+"\n")
}

func (t *table) writeRule(out io.Writer, w []int) {
	total := 0
	for i, n := range w {
		if i > 0 {
			total += len(colGap)
		}
		total += n
	}
	io.WriteString(out, t.indent+t.th.rule(repeat("─", total))+"\n")
}

func section(out io.Writer, th theme, title string) {
	io.WriteString(out, "\n"+th.accent(" ::")+" "+th.strong(title)+"\n\n")
}

type fieldRow struct {
	label string
	value string
	note  string
	sub   bool
}

func fields(out io.Writer, th theme, rows []fieldRow) {
	lw, vw := 0, 0
	for _, r := range rows {
		l := displayWidth(r.label)
		if r.sub {
			l += 2
		}
		if l > lw {
			lw = l
		}
		if v := displayWidth(r.value); v > vw {
			vw = v
		}
	}
	for _, r := range rows {
		label := r.label
		if r.sub {
			label = "  " + label
		}
		line := "    " + pad(label, lw, false) + "   " + pad(r.value, vw, true)
		if r.note != "" {
			line += "   " + th.dim(r.note)
		}
		io.WriteString(out, strings.TrimRight(line, " ")+"\n")
	}
}
