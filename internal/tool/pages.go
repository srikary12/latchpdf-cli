package tool

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"math"
	"strconv"
	"strings"

	"github.com/srikary12/latchpdf-cli/internal/mark"
	"github.com/srikary12/latchpdf-cli/internal/pdf"
	"github.com/srikary12/latchpdf-cli/internal/view"
)

// PageList reads "1-3,5,8-" into page positions, counted from 0, in the order given.
func PageList(list string, count int) ([]int, error) {
	var out []int
	for _, part := range strings.Split(list, ",") {
		part = strings.TrimSpace(part)
		from, to, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(from)
		b := a
		if isRange {
			b = count
			if to != "" {
				var err2 error
				if b, err2 = strconv.Atoi(to); err2 != nil {
					err = err2
				}
			}
		}
		if err != nil {
			return nil, fmt.Errorf("%q isn't a page number. Use a list such as 1-3,5,8-", part)
		}
		for _, n := range []int{a, b} {
			if n < 1 || n > count {
				if count == 1 {
					return nil, fmt.Errorf("there's no page %d. The file has 1 page", n)
				}
				return nil, fmt.Errorf("there's no page %d. The file has %d pages", n, count)
			}
		}
		for n := a; ; {
			out = append(out, n-1)
			if n == b {
				break
			}
			if a < b {
				n++
			} else {
				n-- // 5-1 puts pages in reverse
			}
		}
	}
	return out, nil
}

// All lists every page of a file.
func All(f *pdf.File) []pdf.Part {
	pages, _ := f.Pages()
	out := make([]pdf.Part, len(pages))
	for i := range out {
		out[i] = pdf.Part{File: f, Page: i}
	}
	return out
}

// Cover is an area to destroy.
type Cover struct {
	Box   mark.Box
	Color color.Color
}

// Flatten replaces a page with a picture of itself with areas painted out, so what was underneath no
// longer exists in the file.
func Flatten(d *view.Document, f *pdf.File, page int, covers []Cover) (*pdf.Picture, error) {
	pages, err := f.Pages()
	if err != nil {
		return nil, err
	}
	w, h := pages[page].Size()
	k := min(200.0/72, 5000/max(w, h))
	m, err := d.Render(page, max(1, int(math.Ceil(w*k))), max(1, int(math.Ceil(h*k))))
	if err != nil {
		return nil, err
	}
	kx, ky := float64(m.Rect.Dx())/w, float64(m.Rect.Dy())/h
	for _, c := range covers {
		area := image.Rect(int(math.Floor(c.Box.X*kx)), int(math.Floor(c.Box.Y*ky)),
			int(math.Ceil((c.Box.X+c.Box.W)*kx)), int(math.Ceil((c.Box.Y+c.Box.H)*ky)))
		draw.Draw(m, area, image.NewUniform(c.Color), image.Point{}, draw.Src)
	}
	return Photo(m, w, h)
}

// Find locates words on a page, in points from the top left as displayed.
func Find(d *view.Document, f *pdf.File, page int, words string, matchCase bool) (boxes []mark.Box, matches int, err error) {
	found, err := d.Find(page, words, matchCase)
	if err != nil {
		return nil, 0, err
	}
	pages, err := f.Pages()
	if err != nil {
		return nil, 0, err
	}
	p := pages[page]
	m := p.ToDisplay(0)
	_, height := p.Size()
	for _, match := range found {
		for _, r := range match {
			x1, y1 := pdf.Apply(m, r[0], r[1])
			x2, y2 := pdf.Apply(m, r[2], r[3])
			// Leave a little room, as letters can reach past their box.
			const room = 1.5
			left, low := min(x1, x2)-room, min(y1, y2)-room
			wide, tall := max(x1, x2)+room-left, max(y1, y2)+room-low
			boxes = append(boxes, mark.Box{X: left, Y: height - low - tall, W: wide, H: tall})
		}
	}
	return boxes, len(found), nil
}

// Leftovers says where words still appear outside the pages' own text.
func Leftovers(data []byte, words []string) (bool, error) {
	f, err := pdf.Open(data)
	if err != nil {
		return false, err
	}
	_, reached, err := pdf.Rewrite(f, pdf.Changes{})
	if err != nil {
		return false, err
	}
	has := func(s string) bool {
		s = strings.ToLower(s)
		for _, w := range words {
			if strings.Contains(s, strings.ToLower(w)) {
				return true
			}
		}
		return false
	}
	var look func(o pdf.Object) bool
	look = func(o pdf.Object) bool {
		switch v := o.(type) {
		case pdf.String:
			return has(pdf.Text(v))
		case pdf.Array:
			for _, x := range v {
				if look(x) {
					return true
				}
			}
		case pdf.Dict:
			for _, x := range v {
				if look(x) {
					return true
				}
			}
		case *pdf.Stream:
			if v.Dict["Type"] == pdf.Name("Metadata") {
				if text, err := f.Decoded(v); err == nil && has(string(text)) {
					return true
				}
			}
			return look(v.Dict)
		}
		return false
	}
	for _, n := range reached {
		if look(f.Object(n)) {
			return true, nil
		}
	}
	return false, nil
}
