package mark

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"

	"github.com/srikary12/latchpdf-cli/internal/pdf"
)

// Font is a TrueType or OpenType font. Only the letters used go into the PDF.
type Font struct {
	Font *sfnt.Font
	buf  sfnt.Buffer
	used []rune
}

// OpenFont reads a .ttf, .otf or .ttc file.
func OpenFont(path string) (*Font, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := sfnt.ParseCollection(data)
	if err != nil {
		return nil, fmt.Errorf("%s isn't a font that can be used", path)
	}
	f, err := c.Font(0)
	if err != nil {
		return nil, fmt.Errorf("%s isn't a font that can be used", path)
	}
	return &Font{Font: f}, nil
}

// Fonts with many languages that computers often have.
var common = []string{
	"/System/Library/Fonts/Supplemental/Arial Unicode.ttf",
	"/Library/Fonts/Arial Unicode.ttf",
	"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
	"/usr/share/fonts/dejavu/DejaVuSans.ttf",
	"/usr/share/fonts/TTF/DejaVuSans.ttf",
	"/usr/share/fonts/dejavu-sans-fonts/DejaVuSans.ttf",
	"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
	"/usr/share/fonts/noto-cjk/NotoSansCJK-Regular.ttc",
	"/usr/share/fonts/truetype/noto/NotoSans-Regular.ttf",
	"/usr/share/fonts/truetype/liberation/LiberationSans-Regular.ttf",
}

// Supports says whether the font can show the text properly.
func (f *Font) Supports(s string) bool {
	for _, r := range s {
		if g, err := f.Font.GlyphIndex(&f.buf, r); r != '\n' && (err != nil || g == 0) {
			return false
		}
	}
	return true
}

// These need letters to be joined, reordered or written right to left, which isn't done here.
var needsShaping = []*unicode.RangeTable{unicode.Arabic, unicode.Hebrew, unicode.Syriac, unicode.Thaana, unicode.Nko,
	unicode.Devanagari, unicode.Bengali, unicode.Gurmukhi, unicode.Gujarati, unicode.Oriya, unicode.Tamil, unicode.Telugu,
	unicode.Kannada, unicode.Malayalam, unicode.Sinhala, unicode.Thai, unicode.Lao, unicode.Tibetan, unicode.Myanmar,
	unicode.Khmer, unicode.Mongolian, unicode.Mn}

// FontFor picks a font that can show the text. It's nil if Helvetica, which every PDF reader has, will do.
func FontFor(text, path string) (*Font, error) {
	if strings.ContainsFunc(text, func(r rune) bool { return unicode.In(r, needsShaping...) }) {
		return nil, errors.New("this text is in a script whose letters have to be joined or arranged, which this tool can't do yet. The LatchPDF app for Mac can")
	}
	if path != "" {
		f, err := OpenFont(path)
		if err == nil && !f.Supports(text) {
			err = fmt.Errorf("%s doesn't have every letter in this text", path)
		}
		return f, err
	}
	if Plain(text) {
		return nil, nil
	}
	for _, p := range common {
		if f, err := OpenFont(p); err == nil && f.Supports(text) {
			return f, nil
		}
	}
	return nil, errors.New("this text needs a font that has its letters. Choose one with --font")
}

// draw writes lines of text with fonts made of just the letters used, 255 to a font.
func (f *Font) draw(c pdf.Canvas, lines []string, size float64) string {
	f.used = nil
	for _, l := range lines {
		for _, r := range l {
			if !slices.Contains(f.used, r) {
				f.used = append(f.used, r)
			}
		}
	}
	names := []pdf.Name{}
	for group := range slices.Chunk(f.used, 255) {
		names = append(names, c.Name("Font", f.embed(c, group)))
	}
	var b strings.Builder
	last := -1
	for _, l := range lines {
		for _, r := range l {
			i := slices.Index(f.used, r)
			if i/255 != last {
				last = i / 255
				fmt.Fprintf(&b, "/%s %s Tf ", names[last], n(size))
			}
			fmt.Fprintf(&b, "<%02x> Tj ", i%255+1)
		}
		b.WriteString("T*\n")
	}
	return b.String()
}

func (f *Font) embed(c pdf.Canvas, letters []rune) pdf.Dict {
	em := fixed.I(int(f.Font.UnitsPerEm()))
	at := func(p fixed.Point26_6) string { return n(float64(p.X)/64) + " " + n(-float64(p.Y)/64) }
	shapes, order, widths, box := pdf.Dict{}, pdf.Array{1}, pdf.Array{}, fixed.Rectangle26_6{}
	var words strings.Builder
	for i, r := range letters {
		g, _ := f.Font.GlyphIndex(&f.buf, r)
		wide, _ := f.Font.GlyphAdvance(&f.buf, g, em, font.HintingNone)
		segments, err := f.Font.LoadGlyph(&f.buf, g, em, nil)
		var b strings.Builder
		if err != nil {
			segments = nil
		}
		bounds := segments.Bounds()
		box = box.Union(bounds)
		fmt.Fprintf(&b, "%s 0 %s %s %s %s d1\n", n(float64(wide)/64), n(float64(bounds.Min.X)/64), n(-float64(bounds.Max.Y)/64), n(float64(bounds.Max.X)/64), n(-float64(bounds.Min.Y)/64))
		var pen fixed.Point26_6
		for _, s := range segments {
			switch s.Op {
			case sfnt.SegmentOpMoveTo:
				pen = s.Args[0]
				b.WriteString(at(pen) + " m\n")
			case sfnt.SegmentOpLineTo:
				pen = s.Args[0]
				b.WriteString(at(pen) + " l\n")
			case sfnt.SegmentOpQuadTo:
				q, end := s.Args[0], s.Args[1]
				one := fixed.Point26_6{X: pen.X + (q.X-pen.X)*2/3, Y: pen.Y + (q.Y-pen.Y)*2/3}
				two := fixed.Point26_6{X: end.X + (q.X-end.X)*2/3, Y: end.Y + (q.Y-end.Y)*2/3}
				b.WriteString(at(one) + " " + at(two) + " " + at(end) + " c\n")
				pen = end
			case sfnt.SegmentOpCubeTo:
				pen = s.Args[2]
				b.WriteString(at(s.Args[0]) + " " + at(s.Args[1]) + " " + at(pen) + " c\n")
			}
		}
		if len(segments) > 0 {
			b.WriteString("f\n")
		}
		name := pdf.Name(fmt.Sprintf("g%d", i+1))
		shapes[name] = c.Store(&pdf.Stream{Dict: pdf.Dict{}, Data: []byte(b.String())})
		order, widths = append(order, name), append(widths, pdf.Float(float64(wide)/64))
		fmt.Fprintf(&words, "<%02x> <%x>\n", i+1, []byte(pdf.NewText(string(r))[2:]))
	}
	// Lets the text be selected, searched and copied.
	var m strings.Builder
	m.WriteString("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n/CMapName /Latch def\n/CMapType 2 def\n1 begincodespacerange\n<00> <ff>\nendcodespacerange\n")
	all := strings.SplitAfter(strings.TrimSuffix(words.String(), "\n"), "\n")
	for group := range slices.Chunk(all, 100) {
		fmt.Fprintf(&m, "%d beginbfchar\n%s\nendbfchar\n", len(group), strings.TrimSuffix(strings.Join(group, ""), "\n"))
	}
	m.WriteString("endcmap\nCMapName currentdict /CMap defineresource pop\nend\nend\n")
	scale := pdf.Real(fmt.Sprintf("%.8f", 1/float64(f.Font.UnitsPerEm())))
	return pdf.Dict{"Type": pdf.Name("Font"), "Subtype": pdf.Name("Type3"), "Resources": pdf.Dict{},
		"FontBBox":   pdf.Array{box.Min.X.Floor(), -box.Max.Y.Ceil(), box.Max.X.Ceil(), -box.Min.Y.Floor()},
		"FontMatrix": pdf.Array{scale, 0, 0, scale, 0, 0}, "CharProcs": shapes, "FirstChar": 1, "LastChar": len(letters), "Widths": widths,
		"Encoding":  pdf.Dict{"Type": pdf.Name("Encoding"), "Differences": order},
		"ToUnicode": c.Store(&pdf.Stream{Dict: pdf.Dict{}, Data: []byte(m.String())})}
}
