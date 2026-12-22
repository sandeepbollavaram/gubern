package browser

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
)

// The agent's cursor, drawn on the server onto every browser snapshot (doc
// 37 §2): after an action, the person sees where the agent pointed and
// clicked; in an approval preview, where it is about to. It is drawn here,
// not inside the page, so a page can't hide, move or fake it.

// Mark is what to draw at the cursor.
type Mark int

// Marks.
const (
	MarkPointer Mark = iota // the cursor alone
	MarkClick               // the cursor and a ring: a click here
)

var (
	cursorFill    = color.RGBA{R: 0x37, G: 0x8A, B: 0xDD, A: 0xFF} // Gubern blue
	cursorOutline = color.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0xFF}
	ringColor     = color.RGBA{R: 0xE5, G: 0x48, B: 0x4D, A: 0xFF}
)

// cursorShape is a classic arrow, tip at (0,0), in pixels.
var cursorShape = [][2]float64{{0, 0}, {0, 22}, {6, 17}, {10, 26}, {14, 24}, {10, 16}, {17, 16}}

// ErrNotJPEG is returned when a snapshot can't be decoded.
var ErrNotJPEG = errors.New("browser: the snapshot isn't a JPEG")

// DrawCursor returns snap (a JPEG) with the agent's cursor drawn at (x, y)
// in image pixels. Points outside the image are clamped to its edge, so the
// cursor is always visible.
func DrawCursor(snap []byte, x, y int, mark Mark) ([]byte, error) {
	src, err := jpeg.Decode(bytes.NewReader(snap))
	if err != nil {
		return nil, ErrNotJPEG
	}
	b := src.Bounds()
	img := image.NewRGBA(b)
	draw.Draw(img, b, src, b.Min, draw.Src)
	x = clampInt(x, b.Min.X, b.Max.X-1)
	y = clampInt(y, b.Min.Y, b.Max.Y-1)
	if mark == MarkClick {
		ring(img, x, y, 14, 3, ringColor)
	}
	poly := make([][2]float64, len(cursorShape))
	for i, p := range cursorShape {
		poly[i] = [2]float64{float64(x) + p[0], float64(y) + p[1]}
	}
	fillPolygon(img, poly, 2, cursorOutline) // outline: the shape grown by 2px
	fillPolygon(img, poly, 0, cursorFill)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 70}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// fillPolygon fills poly; grow > 0 also fills every pixel within grow of
// its edges (an outline when drawn under the fill).
func fillPolygon(img *image.RGBA, poly [][2]float64, grow float64, c color.RGBA) {
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, p := range poly {
		minX, minY = math.Min(minX, p[0]), math.Min(minY, p[1])
		maxX, maxY = math.Max(maxX, p[0]), math.Max(maxY, p[1])
	}
	b := img.Bounds()
	for py := int(minY - grow - 1); py <= int(maxY+grow+1); py++ {
		for px := int(minX - grow - 1); px <= int(maxX+grow+1); px++ {
			if !(image.Point{X: px, Y: py}).In(b) {
				continue
			}
			fx, fy := float64(px)+0.5, float64(py)+0.5
			if inside(poly, fx, fy) || (grow > 0 && edgeDist(poly, fx, fy) <= grow) {
				img.SetRGBA(px, py, c)
			}
		}
	}
}

func inside(poly [][2]float64, x, y float64) bool {
	in := false
	for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
		xi, yi, xj, yj := poly[i][0], poly[i][1], poly[j][0], poly[j][1]
		if (yi > y) != (yj > y) && x < (xj-xi)*(y-yi)/(yj-yi)+xi {
			in = !in
		}
	}
	return in
}

func edgeDist(poly [][2]float64, x, y float64) float64 {
	d := math.Inf(1)
	for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
		d = math.Min(d, segDist(poly[j], poly[i], x, y))
	}
	return d
}

func segDist(a, b [2]float64, x, y float64) float64 {
	dx, dy := b[0]-a[0], b[1]-a[1]
	t := 0.0
	if l := dx*dx + dy*dy; l > 0 {
		t = math.Max(0, math.Min(1, ((x-a[0])*dx+(y-a[1])*dy)/l))
	}
	px, py := a[0]+t*dx-x, a[1]+t*dy-y
	return math.Hypot(px, py)
}

// ring draws a circle of radius r and the given thickness centred on (x, y).
func ring(img *image.RGBA, x, y, r, thick int, c color.RGBA) {
	b := img.Bounds()
	for py := y - r - thick; py <= y+r+thick; py++ {
		for px := x - r - thick; px <= x+r+thick; px++ {
			d := math.Hypot(float64(px-x), float64(py-y))
			if d >= float64(r) && d <= float64(r+thick) && (image.Point{X: px, Y: py}).In(b) {
				img.SetRGBA(px, py, c)
			}
		}
	}
}
