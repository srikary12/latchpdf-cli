// Package compress makes PDFs smaller by shrinking their pictures and packing their structure tightly.
// Text, links, forms and bookmarks are carried over as they are.
package compress

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"sync"

	"github.com/srikary12/latchpdf-cli/internal/pdf"
	"github.com/srikary12/latchpdf-cli/internal/view"
)

// Level is how much detail pictures keep.
type Level struct {
	DPI     float64
	Quality int
}

var (
	High     = Level{220, 86}
	Balanced = Level{150, 70}
	Small    = Level{96, 48}
)

// between goes from the most detail at 0 to the least at 1.
func between(t float64) Level {
	return Level{300 * math.Pow(40.0/300, t), int(math.Round(90 - 68*t))}
}

type Result struct {
	Data []byte
	// Reached is false when the size asked for couldn't be, and this is the smallest possible.
	Reached bool
	// Unchanged is true when nothing smaller could be made, and Data is the original.
	Unchanged bool
	DPI       int // 0 if no pictures were changed
}

type picture struct {
	num, width, height, bytes int
	shownW, shownH            float64 // in points
	mask                      bool    // transparency for another picture. Kept lossless, because blur shows up as halos
}

type Compressor struct {
	size     int
	original []byte
	file     *pdf.File
	pictures []picture
	mu       sync.Mutex // guards file
}

// New prepares a file for compressing. original is what results are compared to.
func New(original []byte, f *pdf.File) (*Compressor, error) {
	c := &Compressor{size: len(original), original: original, file: f}
	_, reached, err := pdf.Rewrite(f, pdf.Changes{}) // proves every part can be read
	if err != nil {
		return nil, err
	}
	sizes := measure(f)
	type size struct{ w, h float64 }
	masks, skip := map[int]size{}, map[int]bool{}
	var found []picture
	for _, num := range reached {
		s, ok := f.Object(num).(*pdf.Stream)
		if !ok || f.Name(s.Dict["Subtype"]) != "Image" {
			continue
		}
		w, h := sizes.pageW, sizes.pageH
		if at, ok := sizes.shown[num]; ok {
			w, h = at[0], at[1]
		}
		if m, ok := s.Dict["SMask"].(pdf.Ref); ok {
			// Colours already blended with their mask must keep matching it, pixel for pixel.
			if f.Dict(m)["Matte"] != nil {
				skip[num], skip[m.Num] = true, true
			}
			masks[m.Num] = size{max(masks[m.Num].w, w), max(masks[m.Num].h, h)}
		}
		pw, ok1 := f.Int(s.Dict["Width"])
		ph, ok2 := f.Int(s.Dict["Height"])
		length, _ := f.Int(s.Dict["Length"])
		inData, _ := f.Int(s.Dict["SMaskInData"])
		if !ok1 || !ok2 || pw <= 0 || ph <= 0 || pw >= 60_000 || ph >= 60_000 || length <= 2048 || inData != 0 ||
			f.Resolve(s.Dict["ImageMask"]) == true || f.Array(s.Dict["Mask"]) != nil { // one colour marks see-through areas
			continue
		}
		found = append(found, picture{num: num, width: pw, height: ph, bytes: length, shownW: w, shownH: h})
	}
	for _, p := range found {
		if skip[p.num] {
			continue
		}
		if m, ok := masks[p.num]; ok {
			p.mask, p.shownW, p.shownH = true, m.w, m.h
		}
		c.pictures = append(c.pictures, p)
	}
	return c, nil
}

func (c *Compressor) To(l Level) (Result, error) {
	data, err := c.write(l)
	if err != nil {
		return Result{}, err
	}
	return c.finish(data, int(l.DPI), true), nil
}

// ToSize looks for the most detail that still fits.
func (c *Compressor) ToSize(size int) (Result, error) {
	if c.size <= size {
		return Result{Data: c.original, Reached: true, Unchanged: true}, nil
	}
	tidied, _, err := pdf.Rewrite(c.file, pdf.Changes{})
	if err != nil {
		return Result{}, err
	}
	if len(tidied) <= size {
		return c.finish(tidied, 0, true), nil
	}
	if len(c.pictures) == 0 {
		return c.finish(tidied, 0, false), nil
	}
	low, high := 0.0, 1.0
	var best []byte
	var used Level
	for range 7 {
		middle := (low + high) / 2
		l := between(middle)
		data, err := c.write(l)
		if err != nil {
			return Result{}, err
		}
		if len(data) > size {
			low = middle
			continue
		}
		best, used, high = data, l, middle
		if float64(len(data)) > float64(size)*0.94 {
			break
		}
	}
	if best != nil {
		return c.finish(best, int(used.DPI), true), nil
	}
	l := between(1)
	data, err := c.write(l)
	if err != nil {
		return Result{}, err
	}
	return c.finish(data, int(l.DPI), len(data) <= size), nil
}

func (c *Compressor) finish(data []byte, dpi int, reached bool) Result {
	if len(data) >= c.size {
		return Result{Data: c.original, Reached: reached, Unchanged: true}
	}
	if len(c.pictures) == 0 {
		dpi = 0
	}
	return Result{Data: data, Reached: reached, DPI: dpi}
}

func (c *Compressor) write(l Level) ([]byte, error) {
	smaller := map[int]*pdf.Stream{}
	var mu sync.Mutex
	var work sync.WaitGroup
	var failed error
	next := make(chan picture)
	for range min(view.Workers, len(c.pictures)) {
		work.Go(func() {
			e, err := view.NewEngine()
			if err != nil {
				mu.Lock()
				failed = err
				mu.Unlock()
				for range next {
				}
				return
			}
			defer func() { e.Close() }()
			for p := range next {
				if s := c.shrink(e, p, l); s != nil {
					mu.Lock()
					smaller[p.num] = s
					mu.Unlock()
				}
			}
		})
	}
	for _, p := range c.pictures {
		next <- p
	}
	close(next)
	work.Wait()
	if failed != nil {
		return nil, failed
	}
	data, _, err := pdf.Rewrite(c.file, pdf.Changes{Streams: smaller})
	return data, err
}

// shrink returns nil when the picture is better left alone.
func (c *Compressor) shrink(e *view.Engine, p picture, l Level) *pdf.Stream {
	scale := max(p.shownW/72*l.DPI/float64(p.width), p.shownH/72*l.DPI/float64(p.height))
	if scale > 0.9 { // too little to gain for the blur
		scale = 1
	}
	if p.mask && scale == 1 {
		return nil
	}
	w, h := max(1, int(math.Round(float64(p.width)*scale))), max(1, int(math.Round(float64(p.height)*scale)))
	if w*h > 120_000_000 {
		return nil
	}
	c.mu.Lock()
	old := c.file.Object(p.num).(*pdf.Stream).Dict
	page, err := c.file.PicturePage(p.num, w, h)
	c.mu.Unlock()
	if err != nil {
		return nil
	}
	// Letting PDFium draw it handles every way a PDF can store a picture.
	doc, err := e.Open(page, "")
	if err != nil {
		return nil
	}
	defer doc.Close()
	m, err := doc.Render(0, w, h)
	if err != nil {
		return nil
	}
	w, h = m.Rect.Dx(), m.Rect.Dy()
	d := pdf.Dict{"Width": w, "Height": h, "BitsPerComponent": 8}
	for _, k := range []pdf.Name{"Type", "Subtype", "SMask", "Mask", "Intent", "Interpolate", "StructParent", "OC", "Name"} {
		if old[k] != nil {
			d[k] = old[k]
		}
	}
	var data []byte
	gray := p.mask || isGray(m)
	var picture image.Image = m
	if gray {
		g := image.NewGray(m.Rect)
		for i := range g.Pix {
			g.Pix[i] = color.GrayModel.Convert(color.RGBA{m.Pix[4*i], m.Pix[4*i+1], m.Pix[4*i+2], 255}).(color.Gray).Y
		}
		picture = g
		d["ColorSpace"] = pdf.Name("DeviceGray")
		if p.mask {
			data = pdf.Deflate(g.Pix)
			d["Filter"] = pdf.Name("FlateDecode")
		}
	} else {
		d["ColorSpace"] = pdf.Name("DeviceRGB")
	}
	if data == nil {
		var b bytes.Buffer
		if jpeg.Encode(&b, picture, &jpeg.Options{Quality: l.Quality}) != nil {
			return nil
		}
		data = b.Bytes()
		d["Filter"] = pdf.Name("DCTDecode")
	}
	if float64(len(data)) >= float64(p.bytes)*0.95 {
		return nil
	}
	return &pdf.Stream{Dict: d, Data: data}
}

func isGray(m *image.RGBA) bool {
	near := func(a, b byte) bool { return max(a, b)-min(a, b) <= 3 }
	for i := 0; i+3 < len(m.Pix); i += 4 {
		if !near(m.Pix[i], m.Pix[i+1]) || !near(m.Pix[i+1], m.Pix[i+2]) {
			return false
		}
	}
	return true
}

type sizes struct {
	shown        map[int][2]float64
	pageW, pageH float64
}

// measure follows each page's drawing instructions to see how large its pictures appear. Files are
// untrusted, so nothing may run away.
func measure(f *pdf.File) sizes {
	s := sizes{shown: map[int][2]float64{}}
	pages, _ := f.Pages()
	steps := 0
	for _, p := range pages {
		w, h := p.Box[2]-p.Box[0], p.Box[3]-p.Box[1]
		if w*h > s.pageW*s.pageH {
			s.pageW, s.pageH = w, h
		}
		// Phone scanners often save one point per pixel, giving pages a metre wide. Count those as A3.
		oversize := min(1, 1191/max(w, h, 1))
		var follow func(data []byte, names pdf.Dict, m [6]float64, depth int)
		follow = func(data []byte, names pdf.Dict, m [6]float64, depth int) {
			var saved [][6]float64
			pdf.Scan(data, func(op string, args []pdf.Object) bool {
				switch op {
				case "q":
					if len(saved) < 1000 {
						saved = append(saved, m)
					}
				case "Q":
					if n := len(saved); n > 0 {
						m, saved = saved[n-1], saved[:n-1]
					}
				case "cm":
					if x, ok := pdf.Matrix(f, args); ok {
						m = pdf.Multiply(x, m)
					}
				case "Do":
					if steps++; steps > 200_000 {
						return false
					}
					if len(args) == 0 {
						return true
					}
					name, _ := args[len(args)-1].(pdf.Name)
					r, ok := f.Dict(names["XObject"])[name].(pdf.Ref)
					x, ok2 := f.Resolve(r).(*pdf.Stream)
					if !ok || !ok2 {
						return true
					}
					switch f.Name(x.Dict["Subtype"]) {
					case "Image":
						w, h := math.Hypot(m[0], m[1]), math.Hypot(m[2], m[3])
						// Real posters hold more detail than this, and keep it.
						if px, ok := f.Int(x.Dict["Width"]); ok && float64(px) <= w/72*100 {
							w, h = w*oversize, h*oversize
						}
						if w+h < 1e9 {
							old := s.shown[r.Num]
							s.shown[r.Num] = [2]float64{max(old[0], w), max(old[1], h)}
						}
					case "Form":
						if depth >= 12 {
							return true
						}
						inner := m
						if x, ok := pdf.Matrix(f, f.Array(x.Dict["Matrix"])); ok {
							inner = pdf.Multiply(x, m)
						}
						own := f.Dict(x.Dict["Resources"])
						if own == nil {
							own = names
						}
						if data, err := f.Decoded(x); err == nil {
							follow(data, own, inner, depth+1)
						}
					}
				}
				return steps <= 200_000
			})
		}
		follow(f.PageContents(p), f.Dict(p.Dict["Resources"]), [6]float64{1, 0, 0, 1, 0, 0}, 0)
	}
	if s.pageW == 0 {
		s.pageW, s.pageH = 612, 792
	}
	return s
}
