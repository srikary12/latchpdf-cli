package mark

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strings"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

func (c Color) rgba() color.RGBA {
	b := func(f float64) uint8 { return uint8(math.Round(f * 255)) }
	return color.RGBA{b(c.R), b(c.G), b(c.B), 255}
}

// Handwriting fonts that computers often have.
var handwriting = []string{
	"/System/Library/Fonts/Supplemental/SnellRoundhand.ttc",
	"/System/Library/Fonts/Supplemental/Brush Script.ttf",
	"/usr/share/fonts/truetype/dancingscript/DancingScript-Regular.ttf",
	"/usr/share/fonts/opentype/urw-base35/Z003-MediumItalic.otf",
	"/usr/share/fonts/urw-base35/Z003-MediumItalic.otf",
	"/usr/share/fonts/gsfonts/Z003-MediumItalic.otf",
}

// Typed writes a name in a handwriting font.
func Typed(name, path string, ink Color) (image.Image, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("there's no name to write")
	}
	if len([]rune(name)) > 200 {
		return nil, errors.New("that's too long for a signature")
	}
	if _, err := FontFor(name, ""); err != nil && path == "" {
		return nil, err
	}
	var f *Font
	if path != "" {
		var err error
		if f, err = FontFor(name, path); err != nil {
			return nil, err
		}
	} else {
		for _, p := range handwriting {
			if x, err := OpenFont(p); err == nil && x.Supports(name) {
				f = x
				break
			}
		}
		if f == nil {
			x, err := sfnt.Parse(goitalic.TTF)
			if err != nil {
				return nil, err
			}
			if f = (&Font{Font: x}); !f.Supports(name) {
				return nil, errors.New("this name needs a font that has its letters. Choose one with --font")
			}
		}
	}
	face, err := opentype.NewFace(f.Font, &opentype.FaceOptions{Size: 200, DPI: 72, Hinting: font.HintingNone})
	if err != nil {
		return nil, err
	}
	// Script letters swing well outside their box, so leave plenty of room and trim afterwards.
	wide := min(font.MeasureString(face, name).Ceil()+400, 12000)
	m := image.NewRGBA(image.Rect(0, 0, wide, 600))
	d := font.Drawer{Dst: m, Src: image.NewUniform(ink.rgba()), Face: face, Dot: fixed.P(200, 350)}
	d.DrawString(name)
	return Trim(m)
}

// Drawn makes a signature out of strokes, given in points.
func Drawn(strokes []Line) (image.Image, error) {
	const scale = 4
	low, high := Point{math.Inf(1), math.Inf(1)}, Point{math.Inf(-1), math.Inf(-1)}
	room := 0.0
	for _, s := range strokes {
		room = max(room, s.Width+2)
		for _, p := range s.Points {
			low = Point{min(low.X, p.X), min(low.Y, p.Y)}
			high = Point{max(high.X, p.X), max(high.Y, p.Y)}
		}
	}
	w, h := (high.X-low.X+2*room)*scale, (high.Y-low.Y+2*room)*scale
	if len(strokes) == 0 || !(w > 0 && h > 0 && w <= 8000 && h <= 8000) {
		return nil, errors.New("the drawing has to be between 1 and 1900 points in size")
	}
	m := image.NewRGBA(image.Rect(0, 0, int(w)+1, int(h)+1))
	for _, s := range strokes {
		r := vector.NewRasterizer(m.Rect.Dx(), m.Rect.Dy())
		at := func(p Point) Point { return Point{(p.X - low.X + room) * scale, (p.Y - low.Y + room) * scale} }
		dot := func(p Point) {
			// A dense row of dots gives smooth, rounded lines. All turn the same way, so overlaps stay filled.
			radius := s.Width * scale / 2
			for i := range 24 {
				a := float64(i) / 24 * 2 * math.Pi
				x, y := float32(p.X+radius*math.Cos(a)), float32(p.Y+radius*math.Sin(a))
				if i == 0 {
					r.MoveTo(x, y)
				} else {
					r.LineTo(x, y)
				}
			}
			r.ClosePath()
		}
		curve := smooth(s.Points)
		dot(at(curve[0]))
		for i := 1; i < len(curve); i++ {
			a, b := at(curve[i-1]), at(curve[i])
			long := math.Hypot(b.X-a.X, b.Y-a.Y)
			dot(b)
			if long < 0.01 {
				continue
			}
			nx, ny := -(b.Y-a.Y)/long*s.Width*scale/2, (b.X-a.X)/long*s.Width*scale/2
			r.MoveTo(float32(a.X-nx), float32(a.Y-ny))
			r.LineTo(float32(b.X-nx), float32(b.Y-ny))
			r.LineTo(float32(b.X+nx), float32(b.Y+ny))
			r.LineTo(float32(a.X+nx), float32(a.Y+ny))
			r.ClosePath()
		}
		r.Draw(m, m.Rect, image.NewUniform(s.Color.rgba()), image.Point{})
	}
	return Trim(m)
}

// smooth follows the same curves as a drawn line in a PDF.
func smooth(p []Point) []Point {
	if len(p) < 3 {
		return p
	}
	out := []Point{p[0]}
	last := p[0]
	for i := 1; i < len(p); i++ {
		c := p[i-1]
		mid := Point{(c.X + p[i].X) / 2, (c.Y + p[i].Y) / 2}
		for k := 1; k <= 8; k++ {
			t := float64(k) / 8
			u := 1 - t
			out = append(out, Point{u*u*last.X + 2*u*t*c.X + t*t*mid.X, u*u*last.Y + 2*u*t*c.Y + t*t*mid.Y})
		}
		last = mid
	}
	return append(out, p[len(p)-1])
}

// Lift takes a signature off a photo or scan of paper. Pictures that are already see-through are kept.
func Lift(in image.Image) (image.Image, error) {
	b := in.Bounds()
	m := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(m, m.Rect, in, b.Min, draw.Src)
	clear := 0
	for i := 3; i < len(m.Pix); i += 4 {
		if m.Pix[i] < 20 {
			clear++
		}
	}
	if clear*20 > b.Dx()*b.Dy() {
		return Trim(m)
	}
	light := func(i int) int { return (int(m.Pix[i])*3 + int(m.Pix[i+1])*6 + int(m.Pix[i+2])) / 10 }
	var count [256]int
	for i := 0; i < len(m.Pix); i += 4 {
		count[light(i)]++
	}
	// Most of the picture is paper, so the middle brightness is the paper's.
	paper, darkest, seen := 255, -1, 0
	for v, n := range count {
		if n > 0 && darkest < 0 {
			darkest = v
		}
		if seen += n; seen*2 >= b.Dx()*b.Dy() {
			paper = v
			break
		}
	}
	none := errors.New("no signature was found in this picture. Use dark ink on plain white paper")
	if darkest < 0 || paper-darkest <= 40 {
		return nil, none
	}
	start := float64(paper) - float64(paper-darkest)*0.3 // lighter than this is paper or shadow
	full := float64(paper) - float64(paper-darkest)*0.7  // darker than this is solid ink
	var ink [3]int
	n := 0
	for i := 0; i < len(m.Pix); i += 4 {
		if float64(light(i)) <= full {
			for k := range ink {
				ink[k] += int(m.Pix[i+k])
			}
			n++
		}
	}
	if n == 0 {
		return nil, none
	}
	for i := 0; i < len(m.Pix); i += 4 {
		a := min(max((start-float64(light(i)))/(start-full), 0), 1)
		for k := range ink {
			m.Pix[i+k] = uint8(ink[k] / n)
		}
		m.Pix[i+3] = uint8(255 * a)
	}
	return Trim(m)
}

// Trim crops to the visible ink.
func Trim(m image.Image) (image.Image, error) {
	b := m.Bounds()
	box := image.Rectangle{Min: b.Max, Max: b.Min}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := m.At(x, y).RGBA(); a>>8 > 25 {
				box.Min.X, box.Min.Y = min(box.Min.X, x), min(box.Min.Y, y)
				box.Max.X, box.Max.Y = max(box.Max.X, x+1), max(box.Max.Y, y+1)
			}
		}
	}
	if box.Empty() {
		return nil, errors.New("the signature is empty")
	}
	box = box.Inset(-4).Intersect(b)
	out := image.NewNRGBA(image.Rect(0, 0, box.Dx(), box.Dy()))
	draw.Draw(out, out.Rect, m, box.Min, draw.Src)
	return out, nil
}

func PNG(m image.Image) ([]byte, error) {
	var b bytes.Buffer
	err := png.Encode(&b, m)
	return b.Bytes(), err
}
