// Package mark draws text, highlights, lines and signatures onto pages.
package mark

import (
	"fmt"
	"image"
	"math"
	"slices"
	"strings"

	"github.com/srikary12/latchpdf-cli/internal/pdf"
)

// Everything is placed in points from the top left of the page as displayed.
type Point struct{ X, Y float64 }
type Box struct{ X, Y, W, H float64 }
type Color struct{ R, G, B float64 }

type Mark interface {
	draw(c pdf.Canvas, height float64) string
}

type Text struct {
	At    Point // top left
	Words string
	Size  float64
	Color Color
	Font  *Font // nil for Helvetica
}

type Highlight struct {
	Box   Box
	Color Color
}

type Line struct {
	Points []Point
	Width  float64
	Color  Color
}

type Image struct {
	Box     Box
	Picture image.Image // with transparency
}

// Drawing puts marks on a page that's height points tall as displayed.
func Drawing(marks []Mark, height float64) func(pdf.Canvas) []byte {
	return func(c pdf.Canvas) []byte {
		var b strings.Builder
		for _, m := range marks {
			b.WriteString("q\n" + m.draw(c, height) + "Q\n")
		}
		return []byte(b.String())
	}
}

func n(f float64) string { return string(pdf.Float(f)) }

func (c Color) set(op string) string { return n(c.R) + " " + n(c.G) + " " + n(c.B) + " " + op + "\n" }

func (h Highlight) draw(c pdf.Canvas, height float64) string {
	see := c.Name("ExtGState", pdf.Dict{"Type": pdf.Name("ExtGState"), "ca": pdf.Real("0.38")})
	return fmt.Sprintf("/%s gs\n%s%s %s %s %s re f\n", see, h.Color.set("rg"), n(h.Box.X), n(height-h.Box.Y-h.Box.H), n(h.Box.W), n(h.Box.H))
}

func (l Line) draw(_ pdf.Canvas, height float64) string {
	at := func(p Point) string { return n(p.X) + " " + n(height-p.Y) }
	var b strings.Builder
	fmt.Fprintf(&b, "%s%s w 1 J 1 j\n%s m\n", l.Color.set("RG"), n(l.Width), at(l.Points[0]))
	// Curves through the middles of the segments, so hand-drawn lines look smooth.
	last := l.Points[0]
	for i, p := range l.Points {
		if i == 0 && len(l.Points) > 1 {
			continue
		}
		if len(l.Points) == 2 || i == 0 {
			fmt.Fprintf(&b, "%s l\n", at(p))
			continue
		}
		prev := l.Points[i-1]
		mid := Point{(prev.X + p.X) / 2, (prev.Y + p.Y) / 2}
		one := Point{last.X + (prev.X-last.X)*2/3, last.Y + (prev.Y-last.Y)*2/3}
		two := Point{mid.X + (prev.X-mid.X)*2/3, mid.Y + (prev.Y-mid.Y)*2/3}
		fmt.Fprintf(&b, "%s %s %s c\n", at(one), at(two), at(mid))
		last = mid
	}
	fmt.Fprintf(&b, "%s l S\n", at(l.Points[len(l.Points)-1]))
	return b.String()
}

func (i Image) draw(c pdf.Canvas, height float64) string {
	color, mask := Encode(i.Picture)
	if mask != nil {
		color.Dict["SMask"] = c.Store(mask)
	}
	name := c.Name("XObject", color)
	return fmt.Sprintf("%s 0 0 %s %s %s cm /%s Do\n", n(i.Box.W), n(i.Box.H), n(i.Box.X), n(height-i.Box.Y-i.Box.H), name)
}

// Encode stores a picture without loss, with its transparency separately.
func Encode(m image.Image) (color, mask *pdf.Stream) {
	b := m.Bounds()
	rgb, alpha := make([]byte, 0, b.Dx()*b.Dy()*3), make([]byte, 0, b.Dx()*b.Dy())
	solid := true
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, a := m.At(x, y).RGBA()
			if a == 0 {
				rgb = append(rgb, 255, 255, 255)
			} else {
				rgb = append(rgb, byte(r*255/a), byte(g*255/a), byte(bl*255/a))
			}
			alpha = append(alpha, byte(a>>8))
			solid = solid && a == 0xFFFF
		}
	}
	d := func(space pdf.Name) pdf.Dict {
		return pdf.Dict{"Type": pdf.Name("XObject"), "Subtype": pdf.Name("Image"), "Width": b.Dx(), "Height": b.Dy(), "ColorSpace": space, "BitsPerComponent": 8}
	}
	color = &pdf.Stream{Dict: d("DeviceRGB"), Data: rgb}
	if !solid {
		mask = &pdf.Stream{Dict: d("DeviceGray"), Data: alpha}
	}
	return
}

func (t Text) draw(c pdf.Canvas, height float64) string {
	lines := strings.Split(t.Words, "\n")
	start := fmt.Sprintf("BT %s%s TL 1 0 0 1 %s %s Tm\n", t.Color.set("rg"), n(t.Size*1.15), n(t.At.X), n(height-t.At.Y-t.Size*0.9))
	if t.Font != nil {
		return start + t.Font.draw(c, lines, t.Size) + "ET\n"
	}
	name := c.Name("Font", pdf.Dict{"Type": pdf.Name("Font"), "Subtype": pdf.Name("Type1"), "BaseFont": pdf.Name("Helvetica"), "Encoding": pdf.Name("WinAnsiEncoding")})
	b := start + fmt.Sprintf("/%s %s Tf\n", name, n(t.Size))
	for _, l := range lines {
		s, _ := winAnsi(l)
		b += pdf.Write(pdf.String(s)) + " Tj T*\n"
	}
	return b + "ET\n"
}

// The characters Helvetica has beyond Latin-1, for the codes from 128.
var extra = [32]rune{0x20ac, 0, 0x201a, 0x192, 0x201e, 0x2026, 0x2020, 0x2021, 0x2c6, 0x2030, 0x160, 0x2039, 0x152, 0, 0x17d, 0, 0, 0x2018, 0x2019, 0x201c, 0x201d, 0x2022, 0x2013, 0x2014, 0x2dc, 0x2122, 0x161, 0x203a, 0x153, 0, 0x17e, 0x178}

func winAnsi(s string) ([]byte, bool) {
	var out []byte
	for _, r := range s {
		if r >= 32 && r < 127 || r >= 160 && r < 256 {
			out = append(out, byte(r))
		} else if i := slices.Index(extra[:], r); i >= 0 && r != 0 {
			out = append(out, byte(128+i))
		} else {
			return nil, false
		}
	}
	return out, true
}

// Plain reports whether Helvetica can show the text.
func Plain(s string) bool {
	_, ok := winAnsi(strings.ReplaceAll(s, "\n", ""))
	return ok
}

// Fit shrinks a size to fit inside another, keeping its shape.
func Fit(w, h, maxW, maxH float64) (float64, float64) {
	k := math.Min(1, math.Min(maxW/w, maxH/h))
	return w * k, h * k
}
