package pdf

import (
	"fmt"
	"slices"
)

// A Part is one page of a new PDF.
type Part struct {
	File *File
	Page int
	Turn int // extra rotation, in degrees
	// Picture replaces everything on the page, so nothing underneath survives.
	Picture *Picture
	// Drawing returns instructions to add to the page, in points from its bottom left as displayed.
	Drawing func(c Canvas) []byte
}

// Canvas stores what a drawing needs.
type Canvas struct {
	Name  func(kind Name, o Object) Name // for use in the drawing itself
	Store func(o Object) Ref             // for use by other objects
}

// Picture is an image that fills a page of the given size, in points.
type Picture struct {
	Stream        *Stream
	Mask          *Stream
	Width, Height float64
}

// Report says what couldn't be carried over.
type Report struct {
	Signatures, Attachments bool
}

// ToDisplay maps points on the page to where they appear, measured from the bottom left.
func (p *Page) ToDisplay(turn int) [6]float64 {
	b := p.Box
	switch ((p.Rotate+turn)%360 + 360) % 360 {
	case 90:
		return [6]float64{0, -1, 1, 0, -b[1], b[2]}
	case 180:
		return [6]float64{-1, 0, 0, -1, b[2], b[3]}
	case 270:
		return [6]float64{0, 1, -1, 0, b[3], -b[0]}
	}
	return [6]float64{1, 0, 0, 1, -b[0], -b[1]}
}

func Invert(m [6]float64) [6]float64 {
	d := m[0]*m[3] - m[1]*m[2]
	if d == 0 {
		return [6]float64{1, 0, 0, 1, 0, 0}
	}
	return [6]float64{m[3] / d, -m[1] / d, -m[2] / d, m[0] / d, (m[2]*m[5] - m[3]*m[4]) / d, (m[1]*m[4] - m[0]*m[5]) / d}
}

func Apply(m [6]float64, x, y float64) (float64, float64) {
	return m[0]*x + m[2]*y + m[4], m[1]*x + m[3]*y + m[5]
}

type builder struct {
	out     output
	waiting []func()
	report  Report
}

func (b *builder) add(o Object) Ref {
	b.out.objects = append(b.out.objects, o)
	return Ref{len(b.out.objects), 0}
}

func (b *builder) set(r Ref, o Object) { b.out.objects[r.Num-1] = o }

// A copier brings objects over from one file.
type copier struct {
	b       *builder
	f       *File
	done    map[int]Ref
	pages   map[int]Ref  // where each included page went, by its old number
	allPage map[int]bool // every page in the file
	widgets map[int]bool // form boxes on the included pages
	fields  []Ref
}

func (c *copier) copy(o Object) Object {
	switch v := o.(type) {
	case Array:
		out := make(Array, len(v))
		for i, x := range v {
			out[i] = c.copy(x)
		}
		return out
	case Dict:
		out := make(Dict, len(v))
		for k, x := range v {
			out[k] = c.copy(x)
		}
		return out
	case Ref:
		if r, ok := c.pages[v.Num]; ok {
			return r
		}
		if r, ok := c.done[v.Num]; ok {
			return r
		}
		// Following a link to a page that isn't included would bring all of it along.
		if c.allPage[v.Num] || !c.f.exists(v.Num) {
			return nil
		}
		old := c.f.Object(v.Num)
		if t := DictOf(old)["Type"]; t == Name("Pages") || t == Name("Catalog") {
			return nil
		}
		r := c.b.add(nil)
		c.done[v.Num] = r
		c.b.waiting = append(c.b.waiting, func() { c.b.set(r, c.content(old)) })
		return r
	}
	return o
}

func (c *copier) content(o Object) Object {
	switch v := o.(type) {
	case *Stream:
		data, err := c.f.Raw(v)
		if err != nil {
			return nil
		}
		return &Stream{Dict: c.copy(v.Dict.Without("Length", "PieceInfo", "StructParent", "StructParents", "Metadata")).(Dict), Data: data}
	case Dict:
		d := v.Without("PieceInfo", "StructParent", "StructParents")
		if kids := c.f.Array(d["Kids"]); kids != nil && c.isField(d) {
			// Keep only the boxes on the included pages.
			var keep Array
			for _, k := range kids {
				if c.hasWidget(k, 0) {
					keep = append(keep, k)
				}
			}
			d["Kids"] = keep
		}
		return c.copy(d)
	}
	return c.copy(o)
}

func (c *copier) isField(d Dict) bool { return d["FT"] != nil || d["T"] != nil || d["Parent"] != nil }

func (c *copier) hasWidget(o Object, depth int) bool {
	if r, ok := o.(Ref); ok && c.widgets[r.Num] {
		return true
	}
	return depth < 32 && slices.ContainsFunc(c.f.Array(c.f.Dict(o)["Kids"]), func(k Object) bool { return c.hasWidget(k, depth+1) })
}

// top finds the field a form box belongs to, and whether that field is a digital signature.
func (c *copier) top(o Object) (Object, bool) {
	signed := false
	var kind Name
	for range 32 {
		d := c.f.Dict(o)
		if kind == "" {
			kind = c.f.Name(d["FT"])
		}
		signed = signed || c.f.isSignature(d["V"])
		if c.f.Dict(d["Parent"]) == nil {
			break
		}
		o = d["Parent"]
	}
	return o, signed && kind == "Sig"
}

// destination turns any way of naming a place in the file into the page and position itself.
func (f *File) destination(o Object) Array {
	for range 4 {
		switch v := f.Resolve(o).(type) {
		case Array:
			return v
		case Dict:
			o = v["D"]
		case Name:
			o = f.Dict(f.Catalog()["Dests"])[v]
		case String:
			o = f.named(f.Dict(f.Catalog()["Names"])["Dests"], v, 0)
		default:
			return nil
		}
	}
	return nil
}

func (f *File) named(node Object, name String, depth int) Object {
	d := f.Dict(node)
	names := f.Array(d["Names"])
	for i := 0; i+1 < len(names); i += 2 {
		if s, ok := f.Resolve(names[i]).(String); ok && string(s) == string(name) {
			return names[i+1]
		}
	}
	if depth < 32 {
		for _, k := range f.Array(d["Kids"]) {
			if limits := f.Array(f.Dict(k)["Limits"]); len(limits) == 2 {
				low, _ := f.Resolve(limits[0]).(String)
				high, _ := f.Resolve(limits[1]).(String)
				if string(name) < string(low) || string(name) > string(high) {
					continue
				}
			}
			if o := f.named(k, name, depth+1); o != nil {
				return o
			}
		}
	}
	return nil
}

// jump finds where a link or bookmark leads within the file. inside is false for web links and the like.
func (f *File) jump(d Dict) (to Array, inside bool) {
	if d["Dest"] != nil {
		return f.destination(d["Dest"]), true
	}
	if a := f.Dict(d["A"]); a != nil && f.Name(a["S"]) == "GoTo" {
		return f.destination(a["D"]), true
	}
	return nil, false
}

// target copies a destination, or returns nil if its page isn't included.
func (c *copier) target(to Array) Object {
	if len(to) == 0 {
		return nil
	}
	r, ok := to[0].(Ref)
	if !ok {
		return nil
	}
	if _, ok := c.pages[r.Num]; !ok {
		return nil
	}
	return c.copy(to)
}

func (c *copier) annotations(list Array) Array {
	var out Array
	for _, a := range list {
		d := c.f.Dict(a)
		if d == nil {
			continue
		}
		switch c.f.Name(d["Subtype"]) {
		case "Link":
			if to, inside := c.f.jump(d); inside {
				if t := c.target(to); t != nil {
					link := c.copy(d.Without("A", "Dest", "StructParent", "PA")).(Dict)
					link["Dest"] = t
					out = append(out, c.b.add(link))
				}
				continue
			}
		case "Widget":
			top, signed := c.top(a)
			if signed {
				c.b.report.Signatures = true
				continue
			}
			if t, ok := c.copy(top).(Ref); ok && !slices.Contains(c.fields, t) {
				c.fields = append(c.fields, t)
			}
		}
		if r := c.copy(a); r != nil {
			out = append(out, r)
		}
	}
	return out
}

// Assemble makes one PDF out of pages from any number of files, keeping their links, forms and bookmarks.
func Assemble(parts []Part) ([]byte, Report, error) {
	b := &builder{}
	b.out.version = "1.7"
	if len(parts) == 0 {
		return nil, b.report, fmt.Errorf("there are no pages to save")
	}
	tree := b.add(nil)
	var files []*File
	first := map[*File]*copier{}
	var all []*copier
	kids := make(Array, len(parts))
	use := make([]*copier, len(parts))
	repeat := make([]bool, len(parts))
	for i, p := range parts {
		r := b.add(nil)
		kids[i] = r
		if p.File == nil {
			continue
		}
		pages, err := p.File.Pages()
		if err != nil {
			return nil, b.report, err
		}
		if p.Page < 0 || p.Page >= len(pages) {
			return nil, b.report, fmt.Errorf("page %d doesn't exist", p.Page+1)
		}
		c := first[p.File]
		if c == nil {
			c = &copier{b: b, f: p.File, done: map[int]Ref{}, pages: map[int]Ref{}, allPage: map[int]bool{}, widgets: map[int]bool{}}
			for _, x := range pages {
				c.allPage[x.Ref.Num] = true
			}
			first[p.File] = c
			files, all = append(files, p.File), append(all, c)
			if p.File.Dict(p.File.Dict(p.File.Catalog()["Names"])["EmbeddedFiles"]) != nil {
				b.report.Attachments = true
			}
		}
		page := pages[p.Page]
		if _, again := c.pages[page.Ref.Num]; again {
			// A page used twice needs its own form boxes and notes.
			repeat[i] = true
			c = &copier{b: b, f: p.File, done: map[int]Ref{}, pages: c.pages, allPage: c.allPage, widgets: map[int]bool{}}
			all = append(all, c)
		} else {
			c.pages[page.Ref.Num] = r
		}
		use[i] = c
		if p.Picture == nil {
			for _, a := range p.File.Array(page.Dict["Annots"]) {
				if ar, ok := a.(Ref); ok && p.File.Name(p.File.Dict(a)["Subtype"]) == "Widget" {
					if _, signed := c.top(a); !signed {
						c.widgets[ar.Num] = true
					}
				}
			}
		}
	}
	for i, p := range parts {
		b.set(kids[i].(Ref), b.page(p, tree, use[i], first[p.File]))
	}
	b.set(tree, Dict{"Type": Name("Pages"), "Kids": kids, "Count": len(parts)})

	root := Dict{"Type": Name("Catalog"), "Pages": tree}
	b.forms(root, all)
	b.layers(root, files, first)
	b.bookmarks(root, files, first)
	if len(files) == 1 {
		f, c := files[0], first[files[0]]
		for _, k := range []Name{"Lang", "ViewerPreferences", "PageLayout"} {
			if v := f.Catalog()[k]; v != nil {
				root[k] = c.copy(v)
			}
		}
		if i := f.Dict(f.Trailer["Info"]); i != nil {
			b.out.info = b.add(c.copy(i))
		}
	}
	b.out.root = b.add(root)
	for len(b.waiting) > 0 { // grows as objects lead to others
		next := b.waiting[0]
		b.waiting = b.waiting[1:]
		next()
	}
	data, err := b.out.bytes()
	if err != nil {
		return nil, b.report, err
	}
	check, err := Open(data)
	if err != nil {
		return nil, b.report, err
	}
	if pages, err := check.Pages(); err != nil || len(pages) != len(parts) {
		return nil, b.report, fmt.Errorf("the new PDF didn't pass its own check")
	}
	return data, b.report, nil
}

func (b *builder) page(p Part, tree Ref, c, shared *copier) Dict {
	d := Dict{"Type": Name("Page")}
	resources := Dict{}
	var contents Array
	matrix := [6]float64{1, 0, 0, 1, 0, 0}
	if p.Picture != nil {
		w, h := p.Picture.Width, p.Picture.Height
		image := *p.Picture.Stream
		if p.Picture.Mask != nil {
			image.Dict = image.Dict.Clone()
			image.Dict["SMask"] = b.add(p.Picture.Mask)
		}
		d["MediaBox"] = Array{0, 0, Float(w), Float(h)}
		if p.Turn%360 != 0 && p.File == nil {
			d["Rotate"] = (p.Turn%360 + 360) % 360
			page := Page{Box: [4]float64{0, 0, w, h}}
			matrix = Invert(page.ToDisplay(p.Turn))
		}
		resources["XObject"] = Dict{"Picture": b.add(&image)}
		contents = Array{b.add(&Stream{Dict: Dict{}, Data: fmt.Appendf(nil, "q %s 0 0 %s 0 0 cm /Picture Do Q", Float(w), Float(h))})}
	} else {
		pages, _ := p.File.Pages()
		page := pages[p.Page]
		old := page.Dict.Without("Parent", "Annots", "Thumb", "PieceInfo", "StructParents", "Metadata", "B", "Resources", "Contents", "Rotate", "MediaBox", "CropBox")
		d = shared.copy(old).(Dict)
		d["Type"] = Name("Page")
		media, ok := p.File.rect(page.Dict["MediaBox"])
		if !ok {
			media = page.Box
		}
		d["MediaBox"] = box(media)
		if page.Box != media {
			d["CropBox"] = box(page.Box)
		}
		if r := ((page.Rotate+p.Turn)%360 + 360) % 360; r != 0 {
			d["Rotate"] = r
		}
		if a := c.annotations(p.File.Array(page.Dict["Annots"])); len(a) > 0 {
			d["Annots"] = a
		}
		if r := p.File.Dict(page.Dict["Resources"]); r != nil {
			resources = shared.copy(r).(Dict)
		}
		if a := p.File.Array(page.Dict["Contents"]); a != nil {
			contents = shared.copy(a).(Array)
		} else if r := shared.copy(page.Dict["Contents"]); r != nil {
			contents = Array{r}
		}
		matrix = Invert(page.ToDisplay(p.Turn))
	}
	if p.Drawing != nil {
		// The added names go into this page's own list, so other pages aren't affected.
		count := 0
		drawing := p.Drawing(Canvas{Store: b.add, Name: func(kind Name, o Object) Name {
			count++
			name := Name(fmt.Sprintf("Latch%d", count))
			group := Dict{}
			if p.File != nil && p.Picture == nil {
				pages, _ := p.File.Pages()
				if old := p.File.Dict(p.File.Dict(pages[p.Page].Dict["Resources"])[kind]); old != nil {
					for old[name] != nil {
						name += "x"
					}
					group = shared.copy(old).(Dict)
				}
			}
			if mine, ok := resources[kind].(Dict); ok && (count > 1 || p.Picture != nil) {
				for k, v := range mine {
					group[k] = v
				}
			}
			if s, ok := o.(*Stream); ok {
				o = b.add(s)
			}
			group[name] = o
			resources[kind] = group
			return name
		}})
		before := b.add(&Stream{Dict: Dict{}, Data: []byte("q\n")})
		text := fmt.Appendf(nil, "\nQ q %s %s %s %s %s %s cm\n", Float(matrix[0]), Float(matrix[1]), Float(matrix[2]), Float(matrix[3]), Float(matrix[4]), Float(matrix[5]))
		after := b.add(&Stream{Dict: Dict{}, Data: append(append(text, drawing...), "\nQ\n"...)})
		contents = append(append(Array{before}, contents...), after)
	}
	d["Parent"], d["Resources"] = tree, resources
	if len(contents) > 0 {
		d["Contents"] = contents
	}
	return d
}

func box(b [4]float64) Array { return Array{Float(b[0]), Float(b[1]), Float(b[2]), Float(b[3])} }

func (b *builder) forms(root Dict, all []*copier) {
	form := Dict{}
	var fields Array
	names := map[string]bool{}
	for _, c := range all {
		if len(c.fields) == 0 {
			continue
		}
		old := c.f.Dict(c.f.Catalog()["AcroForm"])
		if v, ok := c.f.Resolve(old["NeedAppearances"]).(bool); ok && v {
			form["NeedAppearances"] = true
		}
		look := c.copy(old["DA"])
		if form["DA"] == nil {
			form["DA"] = look
		}
		if dr := c.f.Dict(old["DR"]); dr != nil {
			mine, _ := form["DR"].(Dict)
			if mine == nil {
				mine = Dict{}
			}
			for k, v := range dr {
				group := c.f.Dict(v)
				if group == nil {
					if mine[k] == nil {
						mine[k] = c.copy(v)
					}
					continue
				}
				kept, _ := mine[k].(Dict)
				if kept == nil {
					kept = Dict{}
				}
				for n, x := range group {
					if kept[n] == nil {
						kept[n] = c.copy(x)
					}
				}
				mine[k] = kept
			}
			form["DR"] = mine
		}
		mine := map[string]bool{}
		for _, r := range c.fields {
			fields = append(fields, r)
			// Boxes with the same name share their answer, so tell apart ones from different files. This
			// waits until the field has been copied.
			b.waiting = append(b.waiting, func() {
				d, ok := b.out.objects[r.Num-1].(Dict)
				if !ok {
					return
				}
				name := Text(d["T"])
				for n := 2; names[name] && !mine[name]; n++ {
					name = fmt.Sprintf("%s (%d)", Text(d["T"]), n)
				}
				names[name], mine[name] = true, true
				d = d.Clone()
				if name != Text(d["T"]) {
					d["T"] = NewText(name)
				}
				if d["DA"] == nil && look != nil {
					d["DA"] = look
				}
				b.set(r, d)
			})
		}
	}
	if len(fields) > 0 {
		form["Fields"] = fields
		if form["DA"] == nil {
			delete(form, "DA")
		}
		root["AcroForm"] = b.add(form)
	}
}

// layers keeps hidden layers hidden.
func (b *builder) layers(root Dict, files []*File, by map[*File]*copier) {
	var groups, on, off, order Array
	for _, f := range files {
		old := f.Dict(f.Catalog()["OCProperties"])
		if old == nil {
			continue
		}
		c, d := by[f], f.Dict(old["D"])
		mine := f.Array(old["OCGs"])
		if len(files) == 1 {
			root["OCProperties"] = c.copy(old)
			return
		}
		if f.Name(d["BaseState"]) == "OFF" {
			shown := f.Array(d["ON"])
			for _, g := range mine {
				if !slices.ContainsFunc(shown, func(o Object) bool { return Equal(o, g) }) {
					off = append(off, c.copy(g))
				}
			}
		}
		groups = append(groups, c.copy(mine).(Array)...)
		if a := f.Array(d["ON"]); a != nil {
			on = append(on, c.copy(a).(Array)...)
		}
		if a := f.Array(d["OFF"]); a != nil {
			off = append(off, c.copy(a).(Array)...)
		}
		if a := f.Array(d["Order"]); a != nil {
			order = append(order, c.copy(a).(Array)...)
		}
	}
	if len(groups) > 0 {
		root["OCProperties"] = Dict{"OCGs": groups, "D": Dict{"ON": on, "OFF": off, "Order": order}}
	}
}

// bookmarks keeps those whose page is included.
func (b *builder) bookmarks(root Dict, files []*File, by map[*File]*copier) {
	type node struct {
		d    Dict
		open bool
		kids []*node
	}
	seen := map[*File]map[int]bool{}
	var read func(f *File, o Object, depth int) []*node
	read = func(f *File, o Object, depth int) []*node {
		var out []*node
		for r, ok := o.(Ref); ok && depth < 32 && !seen[f][r.Num] && len(seen[f]) < 100_000; r, ok = o.(Ref) {
			seen[f][r.Num] = true
			old := f.Dict(r)
			n := &node{d: Dict{"Title": NewText(Text(f.Resolve(old["Title"])))}, kids: read(f, old["First"], depth+1)}
			if c, ok := f.Int(old["Count"]); ok {
				n.open = c > 0
			}
			for _, k := range []Name{"C", "F"} {
				if v := f.Resolve(old[k]); v != nil {
					n.d[k] = by[f].copy(v)
				}
			}
			to, _ := f.jump(old)
			if t := by[f].target(to); t != nil {
				n.d["Dest"] = t
			}
			if n.d["Dest"] != nil || len(n.kids) > 0 {
				out = append(out, n)
			}
			o = old["Next"]
		}
		return out
	}
	var top []*node
	for _, f := range files {
		seen[f] = map[int]bool{}
		top = append(top, read(f, f.Dict(f.Catalog()["Outlines"])["First"], 0)...)
	}
	if len(top) == 0 {
		return
	}
	var place func(list []*node, parent Ref, into Dict) int
	place = func(list []*node, parent Ref, into Dict) int {
		refs := make([]Ref, len(list))
		for i := range list {
			refs[i] = b.add(nil)
		}
		shown := len(list)
		for i, n := range list {
			n.d["Parent"] = parent
			if i > 0 {
				n.d["Prev"] = refs[i-1]
			}
			if i+1 < len(list) {
				n.d["Next"] = refs[i+1]
			}
			if len(n.kids) > 0 {
				inside := place(n.kids, refs[i], n.d)
				if n.open {
					n.d["Count"] = inside
					shown += inside
				} else {
					n.d["Count"] = -inside
				}
			}
			b.set(refs[i], n.d)
		}
		into["First"], into["Last"] = refs[0], refs[len(refs)-1]
		return shown
	}
	d := Dict{"Type": Name("Outlines")}
	r := b.add(nil)
	d["Count"] = place(top, r, d)
	b.set(r, d)
	root["Outlines"] = r
}
