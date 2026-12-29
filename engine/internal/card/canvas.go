package card

import (
	_ "embed"
	"image"
	"image/color"
	"math"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

// the project page's fonts at one weight, cut down to printable ASCII
var (
	//go:embed fonts/eczar.ttf
	eczar []byte
	//go:embed fonts/public-sans.ttf
	publicSans []byte
)

type rgba = color.RGBA

type palette struct {
	bg, text, dim        rgba
	pot, onPot, onPotDim rgba
	steam, hot           rgba
	// heat runs from a day with no usage to the busiest quarter
	heat [5]rgba
}

var (
	dark = palette{
		bg: hex(0x14161c), text: hex(0xf3f2ef), dim: hex(0xb6bcc9),
		pot: hex(0xfaf8f3), onPot: hex(0x1b1d24), onPotDim: hex(0x535965),
		steam: hex(0xdc9511), hot: hex(0xffc247),
		heat: [5]rgba{hex(0x262a34), hex(0x5c4215), hex(0x966512), hex(0xdc9511), hex(0xffc94d)},
	}
	light = palette{
		bg: hex(0xfaf8f3), text: hex(0x1b1d24), dim: hex(0x535965),
		pot: hex(0x1b1d24), onPot: hex(0xfaf8f3), onPotDim: hex(0xb6bcc9),
		steam: hex(0xeeb650), hot: hex(0xc67a00),
		heat: [5]rgba{hex(0xe9e5da), hex(0xf7d797), hex(0xeeb03c), hex(0xc67a00), hex(0x7d4a00)},
	}
)

func hex(v uint32) rgba { return rgba{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 0xff} }

type typeface int

const (
	display typeface = iota
	body
)

type canvas struct {
	img   *image.RGBA
	fonts [2]*opentype.Font
	faces map[faceKey]font.Face
}

type faceKey struct {
	typeface typeface
	size     float64
}

func newCanvas() (*canvas, error) {
	cv := &canvas{img: image.NewRGBA(image.Rect(0, 0, Width*scale, Height*scale)), faces: map[faceKey]font.Face{}}
	for i, ttf := range [][]byte{eczar, publicSans} {
		var err error
		if cv.fonts[i], err = opentype.Parse(ttf); err != nil {
			return nil, err
		}
	}
	return cv, nil
}

func (cv *canvas) face(t typeface, size float64) font.Face {
	key := faceKey{t, size}
	f, ok := cv.faces[key]
	if !ok {
		// NewFace has no failing path, its error is there for later options
		f, _ = opentype.NewFace(cv.fonts[t], &opentype.FaceOptions{Size: size * scale, DPI: 72})
		cv.faces[key] = f
	}
	return f
}

func (cv *canvas) width(t typeface, size float64, s string) float64 {
	return float64(font.MeasureString(cv.face(t, size), s)) / 64 / scale
}

// fit is the largest size up to most at which s is no wider than width
func (cv *canvas) fit(t typeface, most float64, s string, width float64) float64 {
	return min(most, most*width/cv.width(t, most, s))
}

func (cv *canvas) text(t typeface, size float64, c rgba, x, y float64, s string) {
	d := font.Drawer{Dst: cv.img, Src: image.NewUniform(c), Face: cv.face(t, size),
		Dot: fixed.Point26_6{X: fixed.Int26_6(x * scale * 64), Y: fixed.Int26_6(y * scale * 64)}}
	d.DrawString(s)
}

func (cv *canvas) textRight(t typeface, size float64, c rgba, x, y float64, s string) {
	cv.text(t, size, c, x-cv.width(t, size, s), y, s)
}

func (cv *canvas) textCentre(t typeface, size float64, c rgba, x, y float64, s string) {
	cv.text(t, size, c, x-cv.width(t, size, s)/2, y, s)
}

func (cv *canvas) truncate(t typeface, size float64, s string, width float64) string {
	if cv.width(t, size, s) <= width {
		return s
	}
	for len(s) > 1 && cv.width(t, size, s+"...") > width {
		s = s[:len(s)-1]
	}
	return s + "..."
}

// a path is made of points, joined by straight lines, and curves
type segment interface{ points() []point }

type point struct{ x, y float64 }

type curve struct{ a, b, end point }

func (p point) points() []point { return []point{p} }
func (c curve) points() []point { return []point{c.a, c.b, c.end} }

func (c curve) along(from point, t float64) point {
	u := 1 - t
	mix := func(p0, p1, p2, p3 float64) float64 {
		return u*u*u*p0 + 3*u*u*t*p1 + 3*u*t*t*p2 + t*t*t*p3
	}
	return point{mix(from.x, c.a.x, c.b.x, c.end.x), mix(from.y, c.a.y, c.b.y, c.end.y)}
}

func (cv *canvas) fill(c rgba, from point, path ...segment) {
	lowX, lowY, highX, highY := from.x, from.y, from.x, from.y
	for _, s := range path {
		for _, p := range s.points() {
			lowX, lowY = min(lowX, p.x), min(lowY, p.y)
			highX, highY = max(highX, p.x), max(highY, p.y)
		}
	}
	box := image.Rect(int(math.Floor(lowX*scale)), int(math.Floor(lowY*scale)), int(math.Ceil(highX*scale)), int(math.Ceil(highY*scale)))
	at := func(p point) (x, y float32) {
		return float32(p.x*scale - float64(box.Min.X)), float32(p.y*scale - float64(box.Min.Y))
	}
	r := vector.NewRasterizer(box.Dx(), box.Dy())
	r.MoveTo(at(from))
	last := from
	for _, s := range path {
		if c, ok := s.(curve); ok {
			// the rasterizer's own curves have visible corners at this size
			const steps = 48
			for i := 1; i < steps; i++ {
				r.LineTo(at(c.along(last, float64(i)/steps)))
			}
		}
		p := s.points()
		last = p[len(p)-1]
		r.LineTo(at(last))
	}
	r.ClosePath()
	r.Draw(cv.img, box, image.NewUniform(c), image.Point{})
}

func (cv *canvas) roundRect(c rgba, x, y, w, h, radius float64) {
	// how far a curve's handles sit from the corner to look like a quarter circle
	k := radius * .4477
	r, b := x+w, y+h
	cv.fill(c, point{x + radius, y},
		point{r - radius, y}, curve{point{r - k, y}, point{r, y + k}, point{r, y + radius}},
		point{r, b - radius}, curve{point{r, b - k}, point{r - k, b}, point{r - radius, b}},
		point{x + radius, b}, curve{point{x + k, b}, point{x, b - k}, point{x, b - radius}},
		point{x, y + radius}, curve{point{x, y + k}, point{x + k, y}, point{x + radius, y}})
}
