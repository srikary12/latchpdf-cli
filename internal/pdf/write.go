package pdf

import (
	"crypto/rand"
	"fmt"
	"strings"
)

// output is a new PDF being put together. Object n is objects[n-1].
type output struct {
	version string
	objects []Object
	root    Ref
	info    Object
	id      String
	lock    *lock
}

func random(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

// bytes writes everything tightly packed.
func (o *output) bytes() ([]byte, error) {
	version := o.version
	if o.lock != nil {
		version = "2.0"
	}
	out := []byte("%PDF-" + version + "\n%\xE2\xE3\xCF\xD3\n")
	type place struct {
		kind byte
		a, b int
	}
	places := map[int]place{}
	put := func(num int, s *Stream, secret bool) {
		d, data := pack(s)
		if o.lock != nil && secret {
			d, data = o.lock.hide(d).(Dict), o.lock.encrypt(data)
		}
		d["Length"] = len(data)
		places[num] = place{1, len(out), 0}
		out = fmt.Appendf(out, "%d 0 obj\n%s\nstream\n", num, Write(d))
		out = append(append(out, data...), "\nendstream\nendobj\n"...)
	}
	var waiting []int
	var packs [][]int
	for i, x := range o.objects {
		if s, ok := x.(*Stream); ok {
			put(i+1, s, true)
			continue
		}
		if o.lock != nil {
			// Apple's PDF reader can't open AES-256 files whose objects are packed together.
			places[i+1] = place{1, len(out), 0}
			out = fmt.Appendf(out, "%d 0 obj\n%s\nendobj\n", i+1, Write(o.lock.hide(x)))
			continue
		}
		if waiting = append(waiting, i+1); len(waiting) == 200 {
			packs, waiting = append(packs, waiting), nil
		}
	}
	if len(waiting) > 0 {
		packs = append(packs, waiting)
	}
	next := len(o.objects) + 1
	for _, p := range packs {
		var head, body strings.Builder
		for i, num := range p {
			fmt.Fprintf(&head, "%d %d ", num, body.Len())
			body.WriteString(Write(o.objects[num-1]) + "\n")
			places[num] = place{2, next, i}
		}
		put(next, &Stream{Dict: Dict{"Type": Name("ObjStm"), "N": len(p), "First": head.Len()}, Data: []byte(head.String() + body.String())}, true)
		next++
	}
	t := Dict{"Type": Name("XRef"), "Root": o.root}
	if o.info != nil {
		t["Info"] = o.info
	}
	if o.id == nil {
		o.id = random(16)
	}
	t["ID"] = Array{o.id, String(random(16))}
	if o.lock != nil {
		places[next] = place{1, len(out), 0}
		out = fmt.Appendf(out, "%d 0 obj\n%s\nendobj\n", next, Write(o.lock.dict))
		t["Encrypt"] = Ref{next, 0}
		next++
	}
	start := len(out)
	places[next] = place{1, start, 0}
	table := []byte{0, 0, 0, 0, 0, 0, 255, 255}
	for n := 1; n <= next; n++ {
		p, ok := places[n]
		if !ok {
			return nil, ErrDamaged
		}
		table = append(table, p.kind, byte(p.a>>32), byte(p.a>>24), byte(p.a>>16), byte(p.a>>8), byte(p.a), byte(p.b>>8), byte(p.b))
	}
	t["Size"], t["W"] = next+1, Array{1, 5, 2}
	put(next, &Stream{Dict: t, Data: table}, false)
	return fmt.Appendf(out, "startxref\n%d\n%%%%EOF\n", start), nil
}

func pack(s *Stream) (Dict, []byte) {
	d := s.Dict.Clone()
	if d["Filter"] == nil && d["F"] == nil && len(s.Data) > 64 {
		if small := Deflate(s.Data); len(small) < len(s.Data) {
			d["Filter"] = Name("FlateDecode")
			delete(d, "DecodeParms")
			return d, small
		}
	}
	return d, s.Data
}

// Changes to make while rewriting a file.
type Changes struct {
	Streams  map[int]*Stream // replacements, by object number
	Password string          // protects the result when not empty
}

// Rewrite makes a fresh, tightly packed copy: only the parts still in use, without old versions. It
// reports which of the file's objects were used.
func Rewrite(f *File, c Changes) ([]byte, []int, error) {
	if f.IsEncrypted() {
		return nil, nil, ErrEncrypted
	}
	numbers := map[int]int{}
	var reached []int
	var renumber func(o Object) Object
	renumber = func(o Object) Object {
		switch v := o.(type) {
		case Array:
			out := make(Array, len(v))
			for i, x := range v {
				out[i] = renumber(x)
			}
			return out
		case Dict:
			out := make(Dict, len(v))
			for k, x := range v {
				out[k] = renumber(x)
			}
			return out
		case Ref:
			if n, ok := numbers[v.Num]; ok {
				return Ref{n, 0}
			}
			if c.Streams[v.Num] == nil && !f.exists(v.Num) {
				return nil
			}
			reached = append(reached, v.Num)
			numbers[v.Num] = len(reached)
			return Ref{len(reached), 0}
		}
		return o
	}
	o := &output{version: f.version()}
	root, ok := renumber(f.Trailer["Root"]).(Ref)
	if !ok {
		return nil, nil, ErrDamaged
	}
	o.root = root
	if r, ok := renumber(f.Trailer["Info"]).(Ref); ok {
		o.info = r
	}
	if id := f.Array(f.Trailer["ID"]); len(id) > 0 {
		o.id, _ = f.Resolve(id[0]).(String)
	}
	for i := 0; i < len(reached); i++ { // grows as objects lead to others
		old := reached[i]
		var value Object
		if s := c.Streams[old]; s != nil {
			value = &Stream{Dict: renumber(s.Dict).(Dict), Data: s.Data}
		} else {
			switch v := f.Object(old).(type) {
			case *Stream:
				data, err := f.Raw(v)
				if err != nil {
					return nil, nil, err
				}
				d := f.cleaned(v.Dict).Without("Length")
				if n := f.Array(d["Filter"]); f.Resolve(d["Filter"]) == nil || n != nil && len(n) == 0 {
					delete(d, "Filter")
				}
				value = &Stream{Dict: renumber(d).(Dict), Data: data}
			case Dict:
				value = renumber(f.cleaned(v))
			case nil:
				if f.isBroken(old) {
					return nil, nil, ErrDamaged
				}
			default:
				value = renumber(v)
			}
		}
		o.objects = append(o.objects, value)
	}
	if c.Password != "" {
		var err error
		if o.lock, err = newLock(c.Password); err != nil {
			return nil, nil, err
		}
	}
	out, err := o.bytes()
	return out, reached, err
}

// cleaned leaves out other apps' private data, page thumbnails, and signatures, which no longer hold
// once anything in the file changes.
func (f *File) cleaned(d Dict) Dict {
	d = d.Without("PieceInfo", "SigFlags")
	switch d["Type"] {
	case Name("Page"):
		delete(d, "Thumb")
	case Name("Catalog"):
		delete(d, "Perms")
		delete(d, "DSS")
	}
	if f.isSignature(d["V"]) {
		delete(d, "V")
	}
	if form, ok := d["AcroForm"].(Dict); ok {
		d["AcroForm"] = form.Without("SigFlags")
	}
	return d
}

func (f *File) isSignature(o Object) bool { return f.Dict(o)["ByteRange"] != nil }

// HasSignatures is true if the file carries digital signatures, which any rewrite loses.
func (f *File) HasSignatures() bool {
	signed, _ := f.SignatureFields()
	return len(signed) > 0
}
