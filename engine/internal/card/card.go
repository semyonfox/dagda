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
	Name   string
	Tokens int64
}

type Day struct {
	// Date is midnight UTC on the local calendar day
	Date   time.Time
	Tokens int64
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
	Days  []Day
	Hours [24]int64
	// Agents and Models are ranked by tokens. OtherAgents and OtherModels hold
	// usage whose name isn't safe to draw
	Agents, Models           []Share
	OtherAgents, OtherModels int64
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
	drawCauldron(cv, p, c)

	const x, w = 640.0, 520.0
	streak := longestStreak(c.Days)
	stats := []struct{ value, label string }{
		{group(int64(c.Sessions)), plural(c.Sessions, "session")},
		{group(int64(len(c.Days))), plural(len(c.Days), "active day")},
		{group(int64(streak)), plural(streak, "day") + " in a row"},
		{percent(c.CacheRead), "from cache"},
	}
	for i, s := range stats {
		sx := x + float64(i)*w/float64(len(stats))
		cv.text(display, cv.fit(display, 50, s.value, 118), p.text, sx, 88, s.value)
		cv.text(body, 18, p.dim, sx, 114, s.label)
	}
	drawDays(cv, p, c, x, 166, w)
	const gap = 36.0
	drawShares(cv, p, x, 424, (w-gap)/2, "Agents", c.Agents, c.OtherAgents, c.Tokens)
	drawShares(cv, p, x+(w+gap)/2, 424, (w-gap)/2, "Models", c.Models, c.OtherModels, c.Tokens)
	return cv.img, nil
}

// drawCauldron draws the logo, with a wisp of steam for each hour of the day
func drawCauldron(cv *canvas, p palette, c Card) {
	// one logo unit in pixels, and where the logo's origin lands
	const u, ox, oy = 12.5, 10.0, 28.0
	at := func(x, y float64) point { return point{ox + x*u, oy + y*u} }

	cv.fill(p.pot, at(41, 17),
		curve{at(38, 23), at(47, 27), at(41, 36)}, at(37, 40), at(39, 44), at(33, 44), at(31, 42),
		curve{at(26.3, 43.3), at(21.7, 43.3), at(17, 42)}, at(15, 44), at(9, 44), at(11, 40), at(7, 36),
		curve{at(1, 27), at(10, 23), at(7, 17)})
	rim := at(3, 12)
	cv.roundRect(p.pot, rim.x, rim.y, 42*u, 4*u, 2*u)

	peak := slices.Max(c.Hours[:])
	const first, last = 5.0, 43.0
	for h, tokens := range c.Hours {
		mid := ox + u*(first+(last-first)*(float64(h)+.5)/24)
		if tokens > 0 {
			tall := 14 + 106*float64(tokens)/float64(peak)
			colour := p.steam
			if tokens == peak {
				colour = p.hot
			}
			wisp(cv, colour, mid, rim.y-5, 17, tall)
		}
		if h%6 == 0 {
			cv.textCentre(body, 18, p.onPotDim, mid, rim.y+31, fmt.Sprintf("%02d:00", h))
		}
	}

	centre := ox + 24*u
	cv.textCentre(body, 18, p.onPotDim, centre, 270, "tokens by hour of the day")
	total := compact(c.Tokens)
	cv.textCentre(display, cv.fit(display, 126, total, 385), p.onPot, centre, 392, total)
	cv.textCentre(body, 27, p.onPot, centre, 432, "tokens")
	line := 480.0
	if n := novels(c.Tokens); n > 0 {
		cv.textCentre(body, 21, p.onPotDim, centre, line, fmt.Sprintf("as much text as %s %s", group(n), plural(int(n), "novel")))
		line += 30
	}
	if !c.HideCost {
		cv.textCentre(body, 21, p.onPotDim, centre, line, money(c.Cost)+" at API list prices")
	}
	cv.textCentre(body, 16, p.dim, centre, 600, "made with dagda")
}

// wisp is the logo's curl of steam, stretched to a height
func wisp(cv *canvas, colour rgba, mid, bottom, wide, tall float64) {
	at := func(x, y float64) point { return point{mid + (x-15.5)/7*wide, bottom + (y-10)/9*tall} }
	cv.fill(colour, at(12, 10),
		curve{at(18, 9), at(10, 3), at(19, 1)},
		curve{at(14, 6), at(22, 9), at(12, 10)})
}

const maxWeeks = 53

// drawDays draws a column for each week and a row for each weekday
func drawDays(cv *canvas, p palette, c Card, x, y, w float64) {
	if c.To.IsZero() {
		cv.text(display, 24, p.text, x, y, "All recorded history")
		return
	}
	start, clipped := c.From, false
	monday := func(t time.Time) time.Time { return t.AddDate(0, 0, -(int(t.Weekday())+6)%7) }
	weeksTo := func(t time.Time) int { return int(monday(t).Sub(monday(start)).Hours() / (24 * 7)) }
	if weeksTo(c.To) >= maxWeeks {
		start, clipped = monday(c.To).AddDate(0, 0, -7*(maxWeeks-1)), true
	}
	heading := period(start, c.To)
	if clipped {
		heading = "Since " + c.From.Format("Jan 2006")
		cv.textRight(body, 14, p.dim, x+w, y+209, fmt.Sprintf("last %d weeks shown", maxWeeks))
	}
	cv.text(display, 24, p.text, x, y, heading)
	if best := busiest(c.Days); best.Tokens > 0 {
		cv.textRight(body, 18, p.dim, x+w, y, "busiest "+day(best.Date, best.Date.Year() != c.To.Year())+", "+compact(best.Tokens))
	}

	const cell, gap, labels = 21.0, 4.0, 40.0
	weeks := weeksTo(c.To) + 1
	pitch := min((w-labels)/float64(weeks), 100)
	wide := pitch - min(gap, pitch*.25)
	top := y + 20
	for i, name := range []string{"Mon", "", "Wed", "", "Fri", "", "Sun"} {
		cv.text(body, 14, p.dim, x, top+float64(i)*(cell+gap)+15.5, name)
	}
	levels := quartiles(c.Days)
	used := map[time.Time]int64{}
	for _, d := range c.Days {
		used[d.Date] = d.Tokens
	}
	for d := start; !d.After(c.To); d = d.AddDate(0, 0, 1) {
		colour := p.heat[0]
		if n := used[d]; n > 0 {
			colour = p.heat[1]
			for i, level := range levels {
				if n >= level {
					colour = p.heat[i+2]
				}
			}
		}
		row := float64((int(d.Weekday()) + 6) % 7)
		cv.roundRect(colour, x+labels+float64(weeksTo(d))*pitch, top+row*(cell+gap), wide, cell, min(4, wide/2))
	}
}

func drawShares(cv *canvas, p palette, x, y, w float64, heading string, rows []Share, other, total int64) {
	const most = 4
	cv.text(display, 24, p.text, x, y, heading)
	shown := min(len(rows), most)
	if len(rows) > most || other > 0 {
		shown = min(len(rows), most-1)
	}
	for _, r := range rows[shown:] {
		other += r.Tokens
	}
	rows = slices.Clone(rows[:shown])
	if other > 0 {
		rows = append(rows, Share{Name: "other", Tokens: other})
	}
	y += 30
	for _, r := range rows {
		part := float64(r.Tokens) / float64(max(total, 1))
		cv.textRight(body, 18, p.text, x+w, y, percent(part))
		cv.text(body, 18, p.text, x, y, cv.truncate(body, 18, r.Name, w-60))
		cv.roundRect(p.heat[0], x, y+8, w, 7, 3.5)
		cv.roundRect(p.hot, x, y+8, max(7, w*min(part, 1)), 7, 3.5)
		y += 41
	}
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

func period(from, to time.Time) string {
	switch {
	case from.Equal(to):
		return to.Format("2 Jan 2006")
	case from.Year() != to.Year():
		return from.Format("2 Jan 2006") + " to " + to.Format("2 Jan 2006")
	}
	return from.Format("2 Jan") + " to " + to.Format("2 Jan 2006")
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

func money(v float64) string {
	if v >= 100 {
		return "$" + group(int64(v+0.5))
	}
	return fmt.Sprintf("$%.2f", v)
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
