// Package card draws a usage summary as an image to share. It shows totals,
// agents and models, never project names, paths or session titles
package card

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"strings"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// the usual link preview size, so a pasted card isn't cropped
const (
	Width  = 1200
	Height = 630
)

type Share struct {
	Name string
	// Value is list value in USD, used for ranking and bar length
	Value  float64
	Tokens int64
}

type Card struct {
	Title    string
	Period   string
	Tokens   int64
	Cost     float64
	Sessions int
	Calls    int
	// CacheRead is the share of tokens served from cache, 0 to 1
	CacheRead   float64
	BusiestDay  string
	BusiestCost float64
	Agents      []Share
	Models      []Share
	// HideCost leaves every dollar figure off and ranks by tokens
	HideCost bool
}

type palette struct {
	bg, panel, text, dim, accent color.RGBA
	bars                         []color.RGBA
}

var (
	dark = palette{
		bg: rgb(0x14, 0x16, 0x1c), panel: rgb(0x1e, 0x21, 0x2a), text: rgb(0xf2, 0xf2, 0xf5), dim: rgb(0x9a, 0x9f, 0xae), accent: rgb(0xf0, 0xb4, 0x29),
		bars: []color.RGBA{rgb(0xf0, 0xb4, 0x29), rgb(0x5b, 0x9c, 0xf6), rgb(0x4c, 0xc3, 0x8a), rgb(0xe0, 0x6c, 0x9f), rgb(0x9b, 0x8a, 0xf4), rgb(0x7a, 0x80, 0x8f)},
	}
	light = palette{
		bg: rgb(0xfa, 0xf8, 0xf3), panel: rgb(0xff, 0xff, 0xff), text: rgb(0x1b, 0x1d, 0x24), dim: rgb(0x60, 0x66, 0x74), accent: rgb(0xb7, 0x79, 0x00),
		bars: []color.RGBA{rgb(0xc6, 0x86, 0x00), rgb(0x25, 0x63, 0xc9), rgb(0x1d, 0x8a, 0x5a), rgb(0xb8, 0x3b, 0x74), rgb(0x6a, 0x55, 0xd6), rgb(0x6b, 0x70, 0x7d)},
	}
)

func rgb(r, g, b uint8) color.RGBA { return color.RGBA{r, g, b, 0xff} }

type faces struct{ small, body, label, big, huge font.Face }

func loadFaces() (faces, error) {
	regular, err := opentype.Parse(goregular.TTF)
	if err != nil {
		return faces{}, err
	}
	bold, err := opentype.Parse(gobold.TTF)
	if err != nil {
		return faces{}, err
	}
	face := func(f *opentype.Font, size float64) (font.Face, error) {
		return opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
	}
	var fs faces
	for _, spec := range []struct {
		dst  *font.Face
		font *opentype.Font
		size float64
	}{{&fs.small, regular, 20}, {&fs.body, regular, 24}, {&fs.label, bold, 24}, {&fs.big, bold, 40}, {&fs.huge, bold, 88}} {
		if *spec.dst, err = face(spec.font, spec.size); err != nil {
			return faces{}, err
		}
	}
	return fs, nil
}

// Write encodes the card as a PNG
func Write(w io.Writer, c Card, lightTheme bool) error {
	img, err := Draw(c, lightTheme)
	if err != nil {
		return err
	}
	return png.Encode(w, img)
}

func Draw(c Card, lightTheme bool) (*image.RGBA, error) {
	fs, err := loadFaces()
	if err != nil {
		return nil, err
	}
	p := dark
	if lightTheme {
		p = light
	}
	img := image.NewRGBA(image.Rect(0, 0, Width, Height))
	fill(img, img.Bounds(), p.bg)
	fill(img, image.Rect(0, 0, Width, 8), p.accent)

	const left, top = 64, 72
	text(img, fs.label, p.accent, left, top, c.Title)
	text(img, fs.body, p.dim, left, top+36, c.Period)

	// headline: tokens, then what they'd cost at list prices
	text(img, fs.huge, p.text, left, 250, compact(c.Tokens))
	text(img, fs.body, p.dim, left, 290, "tokens")
	y := 360
	if !c.HideCost {
		text(img, fs.big, p.text, left, y, money(c.Cost))
		text(img, fs.body, p.dim, left, y+34, "at API list prices, not a bill")
		y += 90
	}
	text(img, fs.body, p.text, left, y, fmt.Sprintf("%s sessions · %s calls", group(int64(c.Sessions)), group(int64(c.Calls))))
	y += 40
	text(img, fs.body, p.text, left, y, fmt.Sprintf("%.0f%% of tokens read from cache", c.CacheRead*100))
	if c.BusiestDay != "" {
		y += 40
		busy := "busiest day " + c.BusiestDay
		if !c.HideCost {
			busy += " · " + money(c.BusiestCost)
		}
		text(img, fs.body, p.text, left, y, busy)
	}

	// right panel: agents and models with bars
	const px, pw = 620, 516
	fill(img, image.Rect(px, 56, px+pw, Height-32), p.panel)
	ry := shares(img, fs, p, px+32, 104, pw-64, "Agents", c.Agents, c.HideCost)
	shares(img, fs, p, px+32, ry+24, pw-64, "Models", c.Models, c.HideCost)

	text(img, fs.small, p.dim, left, Height-40, "made with dagda · from local agent logs")
	return img, nil
}

// shares draws a ranked list with proportional bars and returns the y after it
func shares(img *image.RGBA, fs faces, p palette, x, y, width int, heading string, rows []Share, byTokens bool) int {
	text(img, fs.label, p.text, x, y, heading)
	y += 20
	if len(rows) > 4 {
		rows = rows[:4]
	}
	var top float64
	for _, r := range rows {
		top = max(top, pick(r, byTokens))
	}
	for i, r := range rows {
		v := pick(r, byTokens)
		y += 34
		name := truncate(fs.body, r.Name, width-140)
		text(img, fs.body, p.text, x, y, name)
		label := money(r.Value)
		if byTokens {
			label = compact(r.Tokens)
		}
		lw := font.MeasureString(fs.body, label).Ceil()
		text(img, fs.body, p.dim, x+width-lw, y, label)
		y += 12
		fill(img, image.Rect(x, y, x+width, y+8), p.bg)
		if top > 0 {
			n := max(4, int(v/top*float64(width)))
			fill(img, image.Rect(x, y, x+n, y+8), p.bars[i%len(p.bars)])
		}
	}
	return y + 20
}

func pick(r Share, byTokens bool) float64 {
	if byTokens {
		return float64(r.Tokens)
	}
	return r.Value
}

func fill(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	draw.Draw(img, r, &image.Uniform{c}, image.Point{}, draw.Src)
}

func text(img *image.RGBA, face font.Face, c color.RGBA, x, y int, s string) {
	d := font.Drawer{Dst: img, Src: &image.Uniform{c}, Face: face, Dot: fixed.P(x, y)}
	d.DrawString(s)
}

func truncate(face font.Face, s string, width int) string {
	if font.MeasureString(face, s).Ceil() <= width {
		return s
	}
	r := []rune(s)
	for len(r) > 1 && font.MeasureString(face, string(r)+"…").Ceil() > width {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}

func compact(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

func money(v float64) string {
	if v >= 1000 {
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
