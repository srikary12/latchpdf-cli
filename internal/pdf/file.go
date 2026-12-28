package pdf

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type entryKind byte

const (
	free entryKind = iota
	at
	packed
)

type entry struct {
	kind entryKind
	a, b int // offset and generation, or the object stream and position in it
}

// File is a PDF's structure, read without changing a byte. Signatures depend on the exact bytes.
type File struct {
	Bytes          []byte
	Trailer        Dict
	entries        map[int]entry
	startxref      int
	usesXrefStream bool
	cache          map[int]Object
	loading        map[int]bool
	packs          map[int]map[int]Object
	pages          []*Page
}

func Open(data []byte) (*File, error) {
	f := &File{Bytes: data, entries: map[int]entry{}, cache: map[int]Object{}, loading: map[int]bool{}, packs: map[int]map[int]Object{}}
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return nil, ErrDamaged
	}
	floor := max(0, len(data)-4096)
	i := bytes.LastIndex(data[floor:], []byte("startxref"))
	if i < 0 {
		return nil, ErrDamaged
	}
	l := Lexer{data, floor + i + 9}
	start, ok := number(l.Word())
	if !ok {
		return nil, ErrDamaged
	}
	f.startxref = start
	next, seen := []int{start}, map[int]bool{}
	for len(next) > 0 {
		offset := next[0]
		next = next[1:]
		if offset < 0 || offset >= len(data) || len(seen) >= 2000 {
			return nil, ErrDamaged
		}
		if seen[offset] {
			continue
		}
		seen[offset] = true
		t, err := f.readXref(offset, len(seen) == 1)
		if err != nil {
			return nil, err
		}
		if f.Trailer == nil {
			f.Trailer = t
		}
		for _, k := range []Name{"XRefStm", "Prev"} {
			if n, ok := t[k].(int); ok {
				next = append(next, n)
			}
		}
	}
	if f.Trailer["Root"] == nil {
		return nil, ErrDamaged
	}
	return f, nil
}

func (f *File) IsEncrypted() bool { return f.Trailer["Encrypt"] != nil }

func (f *File) readXref(offset int, newest bool) (Dict, error) {
	l := Lexer{f.Bytes, offset}
	if l.take("xref") {
		for !l.take("trailer") {
			first, ok1 := number(l.Word())
			count, ok2 := number(l.Word())
			if !ok1 || !ok2 || first < 0 || count < 0 || count > len(f.Bytes)/8 {
				return nil, ErrDamaged
			}
			for n := range count {
				pos, ok1 := number(l.Word())
				gen, ok2 := number(l.Word())
				kind := l.Word()
				if !ok1 || !ok2 || kind != "n" && kind != "f" {
					return nil, ErrDamaged
				}
				if _, known := f.entries[first+n]; !known {
					if kind == "n" {
						f.entries[first+n] = entry{at, pos, gen}
					} else {
						f.entries[first+n] = entry{}
					}
				}
			}
		}
		o, err := l.Object()
		if d, ok := o.(Dict); ok && err == nil {
			return d, nil
		}
		return nil, ErrDamaged
	}
	if newest {
		f.usesXrefStream = true
	}
	_, o, err := f.readObject(offset)
	s, ok := o.(*Stream)
	if err != nil || !ok || s.Dict["Type"] != Name("XRef") {
		return nil, ErrDamaged
	}
	var w []int
	wide := 0
	if a, ok := s.Dict["W"].(Array); ok {
		for _, x := range a {
			n, ok := x.(int)
			if !ok || n < 0 || n > 7 {
				return nil, ErrDamaged
			}
			w = append(w, n)
			wide += n
		}
	}
	size, ok := s.Dict["Size"].(int)
	if len(w) != 3 || wide == 0 || !ok || size < 0 {
		return nil, ErrDamaged
	}
	data, err := f.Decoded(s)
	if err != nil {
		return nil, err
	}
	index := []int{0, size}
	if a, ok := s.Dict["Index"].(Array); ok {
		index = nil
		for _, x := range a {
			n, ok := x.(int)
			if !ok || n < 0 {
				return nil, ErrDamaged
			}
			index = append(index, n)
		}
	}
	field := func(n, fallback int) int {
		if n == 0 {
			return fallback
		}
		v := 0
		for range n {
			v = v<<8 | int(data[0])
			data = data[1:]
		}
		return v
	}
	for i := 0; i+1 < len(index); i += 2 {
		for n := range index[i+1] {
			if len(data) < wide {
				return s.Dict, nil
			}
			kind, a, b := field(w[0], 1), field(w[1], 0), field(w[2], 0)
			if _, known := f.entries[index[i]+n]; known {
				continue
			}
			switch kind {
			case 1:
				f.entries[index[i]+n] = entry{at, a, b}
			case 2:
				f.entries[index[i]+n] = entry{packed, a, b}
			default:
				f.entries[index[i]+n] = entry{}
			}
		}
	}
	return s.Dict, nil
}

// readObject reads "n g obj ..." at a byte offset.
func (f *File) readObject(offset int) (int, Object, error) {
	if offset < 0 || offset >= len(f.Bytes) {
		return 0, nil, ErrDamaged
	}
	l := Lexer{f.Bytes, offset}
	num, ok1 := number(l.Word())
	_, ok2 := number(l.Word())
	if !ok1 || !ok2 || !l.take("obj") {
		return 0, nil, ErrDamaged
	}
	o, err := l.Object()
	if err != nil {
		return 0, nil, err
	}
	if d, ok := o.(Dict); ok && l.take("stream") {
		if l.I < len(l.B) && l.B[l.I] == 13 {
			l.I++
		}
		if l.I < len(l.B) && l.B[l.I] == 10 {
			l.I++
		}
		return num, &Stream{Dict: d, start: l.I}, nil
	}
	return num, o, nil
}

func (f *File) Object(num int) Object {
	if o, ok := f.cache[num]; ok {
		return o
	}
	if f.loading[num] {
		return nil
	}
	f.loading[num] = true
	defer delete(f.loading, num)
	var value Object
	switch e := f.entries[num]; e.kind {
	case at:
		if n, o, err := f.readObject(e.a); err == nil && n == num {
			value = o
		}
	case packed:
		value = f.unpack(e.a)[num]
	}
	f.cache[num] = value
	return value
}

func (f *File) Resolve(o Object) Object {
	for range 20 {
		r, ok := o.(Ref)
		if !ok {
			return o
		}
		o = f.Object(r.Num)
	}
	return nil
}

func (f *File) Dict(o Object) Dict   { return DictOf(f.Resolve(o)) }
func (f *File) Array(o Object) Array { a, _ := f.Resolve(o).(Array); return a }
func (f *File) Name(o Object) Name   { n, _ := f.Resolve(o).(Name); return n }
func (f *File) Int(o Object) (int, bool) {
	n, ok := f.Resolve(o).(int)
	return n, ok
}

// exists is false for objects that were deleted or never written, which count as null.
func (f *File) exists(num int) bool { return f.entries[num].kind != free }

// isBroken is true if an object is listed but can't be read. One that simply says "null" is fine.
func (f *File) isBroken(num int) bool {
	switch e := f.entries[num]; e.kind {
	case at:
		n, _, err := f.readObject(e.a)
		return err != nil || n != num
	case packed:
		_, ok := f.unpack(e.a)[num]
		return !ok
	}
	return false
}

// Raw is a stream's bytes exactly as stored.
func (f *File) Raw(s *Stream) ([]byte, error) {
	if s.start == 0 {
		return s.Data, nil
	}
	n, ok := f.Int(s.Dict["Length"])
	if !ok || n < 0 || n > len(f.Bytes)-s.start {
		return nil, ErrDamaged
	}
	l := Lexer{f.Bytes, s.start + n}
	if !l.take("endstream") {
		return nil, ErrDamaged
	}
	return f.Bytes[s.start : s.start+n], nil
}

func (f *File) unpack(num int) map[int]Object {
	if p, ok := f.packs[num]; ok {
		return p
	}
	out := map[int]Object{}
	f.packs[num] = out
	if f.entries[num].kind != at {
		return out
	}
	s, ok := f.Object(num).(*Stream)
	if !ok {
		return out
	}
	count, ok1 := f.Int(s.Dict["N"])
	first, ok2 := f.Int(s.Dict["First"])
	data, err := f.Decoded(s)
	if !ok1 || !ok2 || err != nil || count < 0 || first < 0 {
		return out
	}
	head := Lexer{data, 0}
	for range min(count, len(data)) {
		n, ok1 := number(head.Word())
		pos, ok2 := number(head.Word())
		if !ok1 || !ok2 || pos < 0 || first+pos >= len(data) {
			break
		}
		if _, known := out[n]; known {
			continue
		}
		body := Lexer{data, first + pos}
		if o, err := body.Object(); err == nil {
			out[n] = o
		}
	}
	return out
}

// Document structure

func (f *File) Catalog() Dict { return f.Dict(f.Trailer["Root"]) }

// A Page with everything it inherits filled in.
type Page struct {
	Ref  Ref
	Dict Dict
	Own  Dict // as written
	// Box is the visible area: left, bottom, right, top.
	Box    [4]float64
	Rotate int
}

// Size as displayed, in points.
func (p *Page) Size() (w, h float64) {
	w, h = p.Box[2]-p.Box[0], p.Box[3]-p.Box[1]
	if p.Rotate%180 != 0 {
		return h, w
	}
	return w, h
}

func (f *File) rect(o Object) ([4]float64, bool) {
	var r [4]float64
	a := f.Array(o)
	if len(a) != 4 {
		return r, false
	}
	for i, x := range a {
		n, ok := Number(f.Resolve(x))
		if !ok {
			return r, false
		}
		r[i] = n
	}
	r = [4]float64{min(r[0], r[2]), min(r[1], r[3]), max(r[0], r[2]), max(r[1], r[3])}
	return r, r[2]-r[0] > 0.1 && r[3]-r[1] > 0.1
}

func (f *File) Pages() ([]*Page, error) {
	if f.pages != nil {
		return f.pages, nil
	}
	var out []*Page
	seen := map[int]bool{}
	var walk func(o Object, inherited Dict, depth int)
	walk = func(o Object, inherited Dict, depth int) {
		r, isRef := o.(Ref)
		if isRef && seen[r.Num] || depth > 64 || len(out) > 100_000 {
			return
		}
		seen[r.Num] = isRef
		d := f.Dict(o)
		if d == nil {
			return
		}
		all := inherited.Clone()
		for _, k := range []Name{"Resources", "MediaBox", "CropBox", "Rotate"} {
			if d[k] != nil {
				all[k] = d[k]
			}
		}
		if kids := f.Array(d["Kids"]); kids != nil && f.Name(d["Type"]) != "Page" {
			for _, k := range kids {
				walk(k, all, depth+1)
			}
			return
		}
		p := &Page{Ref: r, Own: d, Dict: d.Clone()}
		maps.Copy(p.Dict, all)
		media, ok := f.rect(all["MediaBox"])
		if !ok {
			media = [4]float64{0, 0, 612, 792}
		}
		p.Box = media
		if c, ok := f.rect(all["CropBox"]); ok {
			c = [4]float64{max(c[0], media[0]), max(c[1], media[1]), min(c[2], media[2]), min(c[3], media[3])}
			if c[2]-c[0] > 0.1 && c[3]-c[1] > 0.1 {
				p.Box = c
			}
		}
		if n, ok := Number(f.Resolve(all["Rotate"])); ok {
			p.Rotate = ((int(n)%360 + 360) % 360) / 90 * 90
		}
		out = append(out, p)
	}
	walk(f.Catalog()["Pages"], Dict{}, 0)
	if len(out) == 0 {
		return nil, ErrDamaged
	}
	f.pages = out
	return out, nil
}

type SignatureField struct {
	Name  string
	Value Dict
}

// SignatureFields lists every filled-in signature field, in form order, and all the names already taken.
func (f *File) SignatureFields() (signed []SignatureField, names map[string]bool) {
	names = map[string]bool{}
	seen := map[int]bool{}
	var walk func(o Object, prefix string, kind Name, depth int)
	walk = func(o Object, prefix string, kind Name, depth int) {
		if r, ok := o.(Ref); ok {
			if seen[r.Num] {
				return
			}
			seen[r.Num] = true
		}
		d := f.Dict(o)
		if d == nil || depth > 32 {
			return
		}
		name := prefix
		if t, ok := f.Resolve(d["T"]).(String); ok {
			if name != "" {
				name += "."
			}
			name += Text(t)
			names[name] = true
		}
		if n := f.Name(d["FT"]); n != "" {
			kind = n
		}
		if v := f.Dict(d["V"]); kind == "Sig" && v != nil {
			signed = append(signed, SignatureField{name, v})
		}
		for _, k := range f.Array(d["Kids"]) {
			walk(k, name, kind, depth+1)
		}
	}
	for _, x := range f.Array(f.Dict(f.Catalog()["AcroForm"])["Fields"]) {
		walk(x, "", "", 0)
	}
	return
}

// IsLockedByAuthor is true when the author certified the file with "no changes allowed".
func (f *File) IsLockedByAuthor() bool {
	signed, _ := f.SignatureFields()
	for _, s := range signed {
		for _, r := range f.Array(s.Value["Reference"]) {
			d := f.Dict(r)
			if p, ok := f.Int(f.Dict(d["TransformParams"])["P"]); ok && p == 1 && f.Name(d["TransformMethod"]) == "DocMDP" {
				return true
			}
		}
	}
	return false
}

func (f *File) NextNumber() int {
	n, _ := f.Trailer["Size"].(int)
	for k := range f.entries {
		n = max(n, k+1)
	}
	return max(n, 1)
}

type Update struct {
	Ref  Ref
	Body []byte
}

// Append adds objects to the end of the file, leaving everything already there untouched. It returns
// the new file and where each object starts.
func (f *File) Append(objects []Update) ([]byte, map[int]int) {
	out := slices.Clone(f.Bytes)
	if out[len(out)-1] != 10 {
		out = append(out, 10)
	}
	where, gens := map[int]int{}, map[int]int{}
	last := 0
	for _, o := range objects {
		where[o.Ref.Num], gens[o.Ref.Num] = len(out), o.Ref.Gen
		last = max(last, o.Ref.Num)
		out = fmt.Appendf(out, "%d %d obj\n", o.Ref.Num, o.Ref.Gen)
		out = append(append(out, o.Body...), "\nendobj\n"...)
	}
	t := Dict{"Prev": f.startxref}
	for _, k := range []Name{"Root", "Info", "ID"} {
		if f.Trailer[k] != nil {
			t[k] = f.Trailer[k]
		}
	}
	xref := len(out)
	if f.usesXrefStream {
		// A file that uses compressed cross-references has to be extended in the same style.
		own := max(f.NextNumber(), last+1)
		where[own], gens[own] = xref, 0
		var data []byte
		index := Array{}
		for _, n := range slices.Sorted(maps.Keys(where)) {
			p, g := where[n], gens[n]
			data = append(data, 1, byte(p>>32), byte(p>>24), byte(p>>16), byte(p>>8), byte(p), byte(g>>8), byte(g))
			index = append(index, n, 1)
		}
		t["Type"], t["Size"], t["W"], t["Index"], t["Length"] = Name("XRef"), max(f.NextNumber(), own+1), Array{1, 5, 2}, index, len(data)
		out = fmt.Appendf(out, "%d 0 obj\n%s\nstream\n", own, Write(t))
		out = append(append(out, data...), "\nendstream\nendobj\n"...)
	} else {
		t["Size"] = max(f.NextNumber(), last+1)
		out = append(out, "xref\n"...)
		for _, n := range slices.Sorted(maps.Keys(where)) {
			out = fmt.Appendf(out, "%d 1\n%010d %05d n \n", n, where[n], gens[n])
		}
		out = fmt.Appendf(out, "trailer\n%s\n", Write(t))
	}
	return fmt.Appendf(out, "startxref\n%d\n%%%%EOF\n", xref), where
}

// endsCleanly is false if there's anything after the file's own end. It isn't part of the document, but
// a reader that repairs files might still pick it up.
func (f *File) endsCleanly() bool {
	i := bytes.LastIndex(f.Bytes, []byte("startxref"))
	if i < 0 {
		return false
	}
	return string(bytes.Join(bytes.Fields(f.Bytes[i:]), []byte(" "))) == fmt.Sprintf("startxref %d %%%%EOF", f.startxref)
}

// OnlySignaturesAdded says whether a later version of a file only gained signatures. It's deliberately
// strict: anything it doesn't recognise counts as a change.
func OnlySignaturesAdded(old, now *File) bool {
	root, ok := now.Trailer["Root"].(Ref)
	if !ok || !Equal(old.Trailer["Root"], now.Trailer["Root"]) || now.IsEncrypted() || !now.endsCleanly() {
		return false
	}
	form := -1
	if r, ok := now.Catalog()["AcroForm"].(Ref); ok {
		form = r.Num
	}
	isPart := func(o Object) bool {
		if s, ok := o.(*Stream); ok {
			return s.Dict["Type"] == Name("XRef") || s.Dict["Type"] == Name("ObjStm")
		}
		d, ok := o.(Dict)
		if !ok {
			return false
		}
		if d["Type"] == Name("Sig") && d["ByteRange"] != nil {
			return true
		}
		// A signature with a visible box could cover up what's on the page.
		r := now.Array(d["Rect"])
		return d["FT"] == Name("Sig") && d["AP"] == nil && d["A"] == nil && d["AA"] == nil && d["Kids"] == nil &&
			len(r) == 4 && Equal(r[0], r[2]) && Equal(r[1], r[3])
	}
	// Everything that was there still is, in order, followed only by new invisible signature fields.
	grew := func(a, b Object) bool {
		x, y := old.Array(a), now.Array(b)
		if len(y) < len(x) || !Equal(x, y[:len(x)]) && len(x) > 0 {
			return false
		}
		return !slices.ContainsFunc(y[len(x):], func(o Object) bool { return !isPart(now.Resolve(o)) })
	}
	same := func(a, b Object, except ...Name) bool {
		x, ok1 := a.(Dict)
		y, ok2 := b.(Dict)
		return ok1 && ok2 && Equal(x.Without(except...), y.Without(except...))
	}
	formOK := func(a, b Object) bool {
		x, y := old.Resolve(a), now.Resolve(b)
		if x == nil {
			x = Dict{}
		}
		return same(x, y, "Fields", "SigFlags") && grew(DictOf(x)["Fields"], DictOf(y)["Fields"])
	}
	for num, e := range now.entries {
		was, known := old.entries[num]
		if known && was == e {
			continue
		}
		b := now.Object(num)
		var a Object
		if was.kind != free {
			a = old.Object(num)
		}
		if a == nil {
			if b != nil && !isPart(b) {
				return false
			}
			continue
		}
		if _, ok := b.(*Stream); ok {
			return false
		}
		if Equal(a, b) {
			continue
		}
		switch {
		case num == root.Num:
			if !same(a, b, "AcroForm") || !formOK(old.Catalog()["AcroForm"], now.Catalog()["AcroForm"]) {
				return false
			}
		case num == form:
			if !Equal(old.Catalog()["AcroForm"], now.Catalog()["AcroForm"]) || !formOK(a, b) {
				return false
			}
		case DictOf(b)["Type"] == Name("Page"):
			if !same(a, b, "Annots") || !grew(DictOf(a)["Annots"], DictOf(b)["Annots"]) {
				return false
			}
		case DictOf(b)["FT"] == Name("Sig"):
			// An empty signature field that has now been filled in.
			if DictOf(a)["V"] != nil || !same(a, b, "V", "M") {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (f *File) version() string {
	if len(f.Bytes) >= 8 {
		if v := string(f.Bytes[5:8]); strings.Contains("1.6 1.7 2.0", v) {
			return v
		}
	}
	return "1.5"
}
