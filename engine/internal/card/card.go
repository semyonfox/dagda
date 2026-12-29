// Package card draws a usage summary as an image to share. It draws names as
// given, so the caller passes only public agent and model names
package card

import (
	"cmp"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

// the layout uses the usual link preview size, and the PNG has twice the pixels
const (
	Width  = 1200
	Height = 630
	scale  = 2
)

type Share struct {
	Name string
	// Agent is the agent behind most of a model's cost, if it's known
	Agent  string
	Tokens int64
	Cost   float64
	Calls  int
	// Unpriced is set when none of the calls had a price
	Unpriced bool
}

type Day struct {
	// Date is midnight UTC on the local calendar day
	Date   time.Time
	Tokens int64
	// Agent used the most tokens that day. It's empty if its name isn't safe to draw
	Agent string
}

type Card struct {
	From, To time.Time
	Tokens   int64
	Cost     float64
	HideCost bool
	Sessions int
	// CacheRead is the share of tokens served from cache, 0 to 1
	CacheRead float64
	// Days holds the days with usage, oldest first
	Days []Day
	// Agents are ranked by tokens and Models by cost, or by tokens without one.
	// OtherAgents and OtherModels hold usage whose name isn't safe to draw
	Agents, Models           []Share
	OtherAgents, OtherModels Share
}

func Write(w io.Writer, c Card, lightTheme bool) error {
	img, err := Draw(c, lightTheme)
	if err != nil {
		return err
	}
	return png.Encode(w, img)
}

func Draw(c Card, lightTheme bool) (*image.RGBA, error) {
	p := dark
	if lightTheme {
		p = light
	}
	cv, err := newCanvas()
	if err != nil {
		return nil, err
	}
	draw.Draw(cv.img, cv.img.Bounds(), image.NewUniform(p.bg), image.Point{}, draw.Src)
	rows := top(c.Agents, c.OtherAgents)
	agents := make([]string, len(rows))
	for i, r := range rows {
		agents[i] = r.Name
	}
	drawReceipt(cv, c, agents)

	const x, w = 596.0, 544.0
	cv.text(display, 48, p.text, x, 92, "My agents' tab")
	total := compact(c.Tokens)
	cv.text(display, cv.fit(display, 158, total, w), p.text, x-3, 244, total)
	line := "tokens"
	if n := novels(c.Tokens); n > 0 {
		line += fmt.Sprintf(", as much text as %s %s", group(n), plural(int(n), "novel"))
	}
	cv.text(body, 25, p.text, x, 286, line)
	drawDays(cv, p, c, agents, x, 346, w)
	drawAgents(cv, p, rows, agents, c.Tokens, x, 532, w)
	return cv.img, nil
}

func drawReceipt(cv *canvas, c Card, agents []string) {
	const x, y0, w, y1 = 60.0, 30.0, 476.0, 600.0
	const teeth, tooth = 34, 9.0
	const left, right = x + 28, x + w - 28
	var edge []segment
	for i := 1; i <= teeth; i++ {
		edge = append(edge, point{x + float64(i)*w/teeth, y0 + tooth*float64((i+1)%2)})
	}
	for i := range teeth + 1 {
		edge = append(edge, point{x + w - float64(i)*w/teeth, y1 - tooth*float64((i+1)%2)})
	}
	cv.fill(paper.bg, point{x, y0 + tooth}, edge...)
	dashes := func(y float64) {
		for at := left; at < right; at += 10 {
			cv.roundRect(paper.dim, at, y, 6, 1.5, 0)
		}
	}

	drawLogo(cv, left-2, 48, 46)
	cv.text(display, 30, paper.text, left+54, 82, "dagda")
	from, to := "all recorded", "history"
	if !c.To.IsZero() {
		from, to = period(c.From, c.To)
	}
	cv.textRight(mono, 15, paper.dim, right, 68, from)
	cv.textRight(mono, 15, paper.dim, right, 87, to)
	dashes(107)

	money := !c.HideCost && c.Cost > 0
	y := 136.0
	for _, r := range top(c.Models, c.OtherModels) {
		amount, detail := compact(r.Tokens), group(int64(r.Calls))+" "+plural(r.Calls, "call")
		if money {
			amount, detail = dollars(r.Cost), detail+", "+compact(r.Tokens)+" tokens"
			if r.Unpriced {
				amount = "no price"
			}
		}
		cv.roundRect(paper.agent(r.Agent, agents), left, y-15, 7, 36, 2)
		cv.textRight(monoBold, 19, paper.text, right, y, amount)
		cv.text(monoBold, 19, paper.text, left+17, y, cv.truncate(monoBold, 19, r.Name, right-left-30-cv.width(monoBold, 19, amount)))
		cv.text(mono, 15, paper.dim, left+17, y+20, detail)
		y += 48
	}
	y = 314
	dashes(y)
	active := fmt.Sprint(len(c.Days))
	if !c.To.IsZero() {
		active += fmt.Sprintf(" of %d", int(c.To.Sub(c.From).Hours()/24)+1)
	}
	for _, row := range [][2]string{
		{"Tokens", compact(c.Tokens)}, {"From cache", percent(c.CacheRead)},
		{"Sessions", group(int64(c.Sessions))}, {"Active days", active},
	} {
		y += 26
		cv.text(mono, 17, paper.text, left, y, row[0])
		cv.textRight(mono, 17, paper.text, right, y, row[1])
	}
	dashes(434)
	total, note := compact(c.Tokens), "tokens"
	if money {
		total, note = dollars(c.Cost), "at API list prices, not a bill"
	}
	cv.text(display, 38, paper.text, left, 474, "Total")
	cv.textRight(display, cv.fit(display, 38, total, 300), paper.text, right, 474, total)
	cv.textRight(mono, 15, paper.dim, right, 497, note)

	// the bars are decoration and don't encode anything
	seed := 7
	for at := left; at < right-3; {
		seed = (seed*73 + 41) % 997
		bar := 1.5 + float64(seed%3)*1.3
		cv.roundRect(paper.text, at, 515, min(bar, right-at), 60, 0)
		at += bar + 1.7 + float64(seed/7%3)*1.1
	}
}

func drawLogo(cv *canvas, x, y, size float64) {
	at := func(lx, ly float64) point { return point{x + lx*size/48, y + ly*size/48} }
	cv.fill(paper.text, at(41, 17),
		curve{at(38, 23), at(47, 27), at(41, 36)}, at(37, 40), at(39, 44), at(33, 44), at(31, 42),
		curve{at(26.3, 43.3), at(21.7, 43.3), at(17, 42)}, at(15, 44), at(9, 44), at(11, 40), at(7, 36),
		curve{at(1, 27), at(10, 23), at(7, 17)})
	rim := at(3, 12)
	cv.roundRect(paper.text, rim.x, rim.y, 42*size/48, 4*size/48, 2*size/48)
	for _, dx := range []float64{0, 10, 20} {
		cv.fill(logoSteam, at(12+dx, 10),
			curve{at(18+dx, 9), at(10+dx, 3), at(19+dx, 1)},
			curve{at(14+dx, 6), at(22+dx, 9), at(12+dx, 10)})
	}
	cv.fill(paper.bg, at(17.1, 22.7), at(24.7, 29), at(17.1, 35.3), at(14.9, 32.7), at(19.3, 29), at(14.9, 25.3))
	cv.fill(paper.bg, at(25, 31.3), at(32, 31.3), at(32, 34.7), at(25, 34.7))
}

const maxWeeks = 53

// drawDays draws a square for each day in its main agent's colour. Up to 40
// days read left to right, longer periods get a column for each week
func drawDays(cv *canvas, p palette, c Card, agents []string, x, y, w float64) {
	if c.To.IsZero() {
		cv.text(display, 24, p.text, x, y, "All recorded history")
		return
	}
	streak := longestStreak(c.Days)
	cv.text(display, 24, p.text, x, y, fmt.Sprintf("%d %s in a row", streak, plural(streak, "day")))
	if best := busiest(c.Days); best.Tokens > 0 {
		cv.textRight(body, 18, p.dim, x+w, y, "busiest "+day(best.Date, best.Date.Year() != c.To.Year())+", "+compact(best.Tokens))
	}

	const tall, across = 103.0, 10
	start, note := c.From, "Each day has its main agent's colour. Stronger means more tokens."
	monday := func(t time.Time) time.Time { return t.AddDate(0, 0, -(int(t.Weekday())+6)%7) }
	since := func(t time.Time) int { return int(t.Sub(start).Hours() / 24) }
	columns, rows := across, since(c.To)/across+1
	place := func(d time.Time) (column, row int) { return since(d) % across, since(d) / across }
	if rows > 4 {
		if oldest := monday(c.To).AddDate(0, 0, -7*(maxWeeks-1)); start.Before(oldest) {
			start, note = oldest, fmt.Sprintf("The last %d weeks, in each day's main agent's colour.", maxWeeks)
		}
		first := monday(start)
		week := func(t time.Time) int { return int(monday(t).Sub(first).Hours() / (24 * 7)) }
		columns, rows = week(c.To)+1, 7
		place = func(d time.Time) (column, row int) { return week(d), (int(d.Weekday()) + 6) % 7 }
	}
	gapX, gapY := min(5, w/float64(columns)*.2), 5.0
	if rows == 7 {
		gapY = 2.5
	}
	wide := (w+gapX)/float64(columns) - gapX
	high := min((tall+gapY)/float64(rows)-gapY, 48)
	levels := quartiles(c.Days)
	used := map[time.Time]Day{}
	for _, d := range c.Days {
		used[d.Date] = d
	}
	for d := start; !d.After(c.To); d = d.AddDate(0, 0, 1) {
		column, row := place(d)
		cx, cy := x+float64(column)*(wide+gapX), y+18+float64(row)*(high+gapY)
		radius := min(5, wide/3, high/3)
		n := used[d].Tokens
		if n == 0 {
			line := min(1.5, wide/6)
			cv.roundRect(p.empty, cx, cy, wide, high, radius)
			cv.roundRect(p.bg, cx+line, cy+line, wide-2*line, high-2*line, max(0, radius-line))
			continue
		}
		strength := .4
		for i, level := range levels {
			if n >= level {
				strength = []float64{.6, .8, 1}[i]
			}
		}
		cv.roundRect(mix(p.bg, p.agent(used[d].Agent, agents), strength), cx, cy, wide, high, radius)
	}
	cv.text(body, 15, p.dim, x, y+42+float64(rows)*(high+gapY)-gapY, note)
}

func drawAgents(cv *canvas, p palette, rows []Share, agents []string, total int64, x, y, w float64) {
	cv.text(display, 24, p.text, x, y, "Agents")
	const gap = 4.0
	room := w - gap*float64(len(rows)-1)
	const size, key, between = 18.0, 20.0, 20.0
	names, shares := make([]string, len(rows)), make([]string, len(rows))
	labels := 0.0
	for i, r := range rows {
		names[i], shares[i] = r.Name, " "+percent(float64(r.Tokens)/float64(max(total, 1)))
		if r.Name == otherName {
			names[i] = "others"
		}
		labels += key + cv.width(body, size, names[i]+shares[i])
	}
	if labels+between*float64(len(rows)-1) > w {
		each := (w+between)/float64(len(rows)) - between - key
		for i := range names {
			names[i] = cv.truncate(body, size, names[i], each-cv.width(body, size, shares[i]))
		}
	}
	at, lx := x, x
	for i, r := range rows {
		colour := p.agent(r.Name, agents)
		wide := max(3, room*min(float64(r.Tokens)/float64(max(total, 1)), 1))
		wide = min(wide, x+w-at)
		cv.roundRect(colour, at, y+12, wide, 20, min(4, wide/2))
		at += wide + gap
		cv.roundRect(colour, lx, y+50, 14, 14, 3)
		cv.text(body, size, p.text, lx+key, y+63, names[i]+shares[i])
		lx += key + cv.width(body, size, names[i]+shares[i]) + between
	}
}

const otherName = "everything else"

// top is the first three rows, then the rest as one
func top(rows []Share, other Share) []Share {
	const most = 4
	shown := min(len(rows), most)
	if len(rows) > most || other.Calls > 0 || other.Tokens > 0 {
		shown = min(len(rows), most-1)
	}
	other.Unpriced = other.Calls == 0 || other.Unpriced
	for _, r := range rows[shown:] {
		other.Tokens += r.Tokens
		other.Cost += r.Cost
		other.Calls += r.Calls
		other.Unpriced = other.Unpriced && r.Unpriced
	}
	rows = slices.Clone(rows[:shown])
	if other.Tokens > 0 {
		other.Name = otherName
		rows = append(rows, other)
	}
	return rows
}

func longestStreak(days []Day) int {
	best, run := 0, 0
	for i, d := range days {
		if i == 0 || !days[i-1].Date.AddDate(0, 0, 1).Equal(d.Date) {
			run = 0
		}
		run++
		best = max(best, run)
	}
	return best
}

func busiest(days []Day) Day {
	var best Day
	for _, d := range days {
		if d.Tokens > best.Tokens {
			best = d
		}
	}
	return best
}

// quartiles splits the active days into four shades with about as many days each
func quartiles(days []Day) [3]int64 {
	var out [3]int64
	if len(days) == 0 {
		return out
	}
	byTokens := slices.SortedFunc(slices.Values(days), func(a, b Day) int { return cmp.Compare(a.Tokens, b.Tokens) })
	for i := range out {
		out[i] = byTokens[len(byTokens)*(i+1)/4].Tokens
	}
	return out
}

// a novel is about 100,000 words and a token about three quarters of a word
func novels(tokens int64) int64 { return tokens / 133_000 }

func day(t time.Time, withYear bool) string {
	if withYear {
		return t.Format("2 Jan 2006")
	}
	return t.Format("Mon 2 Jan")
}

// period is the dates as two lines
func period(from, to time.Time) (first, second string) {
	switch {
	case from.Equal(to):
		return "", to.Format("2 Jan 2006")
	case from.Year() != to.Year():
		return from.Format("2 Jan 2006") + " to", to.Format("2 Jan 2006")
	}
	return from.Format("2 Jan") + " to", to.Format("2 Jan 2006")
}

func percent(part float64) string {
	switch {
	case part > 0 && part < .01:
		return "<1%"
	case part > .99 && part < 1:
		return "99%"
	}
	return fmt.Sprintf("%.0f%%", part*100)
}

func plural(n int, s string) string {
	if n == 1 {
		return s
	}
	return s + "s"
}

func compact(n int64) string {
	for _, unit := range []struct {
		size float64
		name string
	}{{1e12, "T"}, {1e9, "B"}, {1e6, "M"}, {1e3, "K"}} {
		// 999,950 and up would round to 1000.0K
		if float64(n) >= unit.size*.99995 {
			return fmt.Sprintf("%.1f%s", float64(n)/unit.size, unit.name)
		}
	}
	return fmt.Sprint(n)
}

func dollars(v float64) string {
	whole, cents, _ := strings.Cut(fmt.Sprintf("%.2f", v), ".")
	n, _ := strconv.ParseInt(whole, 10, 64)
	return "$" + group(n) + "." + cents
}

func group(n int64) string {
	s := fmt.Sprint(n)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return b.String()
}
