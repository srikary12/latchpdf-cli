package pdf

import "bytes"

// Scan follows drawing instructions, calling do for each. It stops quietly at anything unreadable, or
// when do returns false.
func Scan(data []byte, do func(op string, args []Object) bool) {
	l := Lexer{B: data}
	var args []Object
	for steps := 0; steps < 20_000_000; steps++ {
		l.SkipSpace()
		if l.I >= len(l.B) {
			return
		}
		c := l.B[l.I]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '\'' || c == '"' {
			mark := l.I
			switch w := l.Word(); w {
			case "true", "false", "null":
				l.I = mark
			case "BI":
				// A picture written straight into the page. Skip its data.
				i := bytes.Index(l.B[l.I:], []byte("ID"))
				if i < 0 {
					return
				}
				for l.I += i + 3; ; l.I += 2 {
					i := bytes.Index(l.B[min(l.I, len(l.B)):], []byte("EI"))
					if i < 0 {
						return
					}
					l.I += i
					if isSpace(l.B[l.I-1]) && (l.I+2 >= len(l.B) || isSpace(l.B[l.I+2])) {
						l.I += 2
						break
					}
				}
				args = nil
				continue
			default:
				if !do(w, args) {
					return
				}
				args = args[:0]
				continue
			}
		}
		o, err := l.Object()
		if err != nil {
			// Skip whatever this is, as PDF viewers do.
			l.I++
			continue
		}
		if len(args) < 512 {
			args = append(args, o)
		}
	}
}

// PageContents is a page's drawing instructions, unpacked.
func (f *File) PageContents(p *Page) []byte {
	list := f.Array(p.Dict["Contents"])
	if list == nil {
		list = Array{p.Dict["Contents"]}
	}
	var out []byte
	for _, x := range list {
		if s, ok := f.Resolve(x).(*Stream); ok {
			if data, err := f.Decoded(s); err == nil && len(out)+len(data) <= largest {
				out = append(append(out, data...), '\n')
			}
		}
	}
	return out
}

// Multiply applies a first, then b.
func Multiply(a, b [6]float64) [6]float64 {
	return [6]float64{a[0]*b[0] + a[1]*b[2], a[0]*b[1] + a[1]*b[3], a[2]*b[0] + a[3]*b[2], a[2]*b[1] + a[3]*b[3],
		a[4]*b[0] + a[5]*b[2] + b[4], a[4]*b[1] + a[5]*b[3] + b[5]}
}

func Matrix(f *File, args []Object) (m [6]float64, ok bool) {
	if len(args) < 6 {
		return m, false
	}
	for i, x := range args[len(args)-6:] {
		if m[i], ok = Number(f.Resolve(x)); !ok {
			return m, false
		}
	}
	return m, true
}

// PicturePage makes a one-page PDF holding only one of the file's pictures, stretched to the page.
func (f *File) PicturePage(num, width, height int) ([]byte, error) {
	s, ok := f.Object(num).(*Stream)
	if !ok {
		return nil, ErrDamaged
	}
	raw, err := f.Raw(s)
	if err != nil {
		return nil, err
	}
	d := Dict{}
	for _, k := range []Name{"Type", "Subtype", "Width", "Height", "ColorSpace", "BitsPerComponent", "Decode", "Filter", "DecodeParms", "Intent"} {
		if s.Dict[k] != nil {
			d[k] = s.Dict[k]
		}
	}
	b := &builder{}
	b.out.version = "1.7"
	c := &copier{b: b, f: f, done: map[int]Ref{}}
	picture := &Stream{Dict: c.copy(d).(Dict), Data: raw}
	tree := b.add(nil)
	page := b.page(Part{Picture: &Picture{Stream: picture, Width: float64(width), Height: float64(height)}}, tree, nil, nil)
	b.set(tree, Dict{"Type": Name("Pages"), "Kids": Array{b.add(page)}, "Count": 1})
	b.out.root = b.add(Dict{"Type": Name("Catalog"), "Pages": tree})
	for len(b.waiting) > 0 {
		next := b.waiting[0]
		b.waiting = b.waiting[1:]
		next()
	}
	return b.out.bytes()
}
