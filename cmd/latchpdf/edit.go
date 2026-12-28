package main

import (
	"errors"
	"fmt"
	"image/color"
	"slices"
	"strings"

	"github.com/srikary12/latchpdf-cli/internal/mark"
	"github.com/srikary12/latchpdf-cli/internal/pdf"
	"github.com/srikary12/latchpdf-cli/internal/tool"
	"github.com/srikary12/latchpdf-cli/internal/view"
)

const placeHelp = `
Positions are in points (72 to an inch) from the top left of the page as you see it. "latchpdf info"
shows how large each page is.
`

const textHelp = `
      --at X,Y        Where the text starts (top left). Needed
      --page N        Which page. 1 if left out
      --size N        Letter size. 14 if left out
      --color COLOR   black, blue, red, green, yellow or a code such as #1a2b3c
      --font PATH     A .ttf, .otf or .ttc font. Helvetica if left out
` + placeHelp + saveHelp + passwordHelp

func text(c *context) error {
	c.saves()
	c.passwords()
	at, page := c.String("at", "", ""), c.Int("page", 1, "")
	points, ink, font := c.Float64("size", 14, ""), c.String("color", "black", ""), c.String("font", "", "")
	args, err := c.read(2, 2)
	if err != nil {
		return err
	}
	if *at == "" {
		return misuse("say where to write with --at X,Y")
	}
	where, err := point(*at)
	if err != nil {
		return err
	}
	if !(*points >= 1 && *points <= 1000) {
		return misuse("--size has to be between 1 and 1000")
	}
	colour, err := colorOf(*ink)
	if err != nil {
		return err
	}
	words := strings.ReplaceAll(strings.ReplaceAll(args[1], "\r\n", "\n"), "\t", "    ")
	if strings.TrimSpace(words) == "" {
		return misuse("there's no text to write")
	}
	f, err := mark.FontFor(words, *font)
	if err != nil {
		return err
	}
	return c.draw(args[0], *page, []mark.Mark{mark.Text{At: where, Words: words, Size: *points, Color: colour, Font: f}})
}

// draw puts marks on one page and saves the file.
func (c *context) draw(path string, page int, marks []mark.Mark) error {
	f, _, err := c.open(path)
	if err != nil {
		return err
	}
	parts := tool.All(f)
	if page < 1 || page > len(parts) {
		return fmt.Errorf("there's no page %d. The file has %s", page, count(len(parts), "page"))
	}
	put(f, parts, page-1, marks)
	c.lost(f, path)
	return c.assemble(parts, path, " (edited)")
}

func put(f *pdf.File, parts []pdf.Part, page int, marks []mark.Mark) {
	pages, _ := f.Pages()
	_, height := pages[page].Size()
	parts[page].Drawing = mark.Drawing(marks, height)
}

const drawHelp = `
      --line "X,Y X,Y ..."   A line through these points. Repeat for more lines. Needed
      --page N               Which page. 1 if left out
      --width N              Thickness. 2 if left out
      --color COLOR          black, blue, red, green, yellow or a code such as #1a2b3c
` + placeHelp + saveHelp + passwordHelp

func linesOf(lines []string, width float64, ink string) ([]mark.Line, error) {
	colour, err := colorOf(ink)
	if err != nil {
		return nil, err
	}
	if !(width > 0 && width <= 200) {
		return nil, misuse("--width has to be between 0 and 200")
	}
	var out []mark.Line
	for _, l := range lines {
		one := mark.Line{Width: width, Color: colour}
		for _, s := range strings.Fields(l) {
			p, err := point(s)
			if err != nil {
				return nil, err
			}
			one.Points = append(one.Points, p)
		}
		if len(one.Points) == 0 {
			return nil, misuse("a --line needs at least one point")
		}
		out = append(out, one)
	}
	return out, nil
}

func drawLines(c *context) error {
	c.saves()
	c.passwords()
	var lines list
	c.Var(&lines, "line", "")
	page, width, ink := c.Int("page", 1, ""), c.Float64("width", 2, ""), c.String("color", "black", "")
	files, err := c.read(1, 1)
	if err != nil {
		return err
	}
	if len(lines) == 0 {
		return misuse(`say what to draw with --line "X,Y X,Y"`)
	}
	strokes, err := linesOf(lines, *width, *ink)
	if err != nil {
		return err
	}
	var marks []mark.Mark
	for _, s := range strokes {
		marks = append(marks, s)
	}
	return c.draw(files[0], *page, marks)
}

const areaHelp = `
      --find WORDS     Every place these words appear. Can be repeated
      --match-case     Tell capital and small letters apart
      --box X,Y,W,H    An area. Can be repeated
      --pages LIST     Which pages, such as 1-3,5. If left out, --find looks at all pages and --box
                       uses page 1`

const highlightHelp = areaHelp + `
      --color COLOR    yellow if left out
` + placeHelp + saveHelp + passwordHelp

const coverHelp = `
Each page with something covered is turned into a picture, so what was underneath is really gone from
it. Text on those pages can no longer be selected. Words inside photos and scans aren't found by
--find: use --box for those, and always look at the result before sharing it.
`

const redactHelp = areaHelp + "\n" + coverHelp + placeHelp + saveHelp + passwordHelp
const eraseHelp = redactHelp

type areas struct {
	words, boxes []string
	matchCase    bool
	pages        string
}

func (c *context) areas() *areas {
	a := &areas{}
	c.Var((*list)(&a.words), "find", "")
	c.Var((*list)(&a.boxes), "box", "")
	c.BoolVar(&a.matchCase, "match-case", false, "")
	c.StringVar(&a.pages, "pages", "", "")
	c.StringVar(&a.pages, "page", "", "")
	return a
}

// find works out the areas on each page.
func (a *areas) find(f *pdf.File, d *view.Document) (map[int][]mark.Box, error) {
	if len(a.words)+len(a.boxes) == 0 {
		return nil, misuse("say what with --find or --box")
	}
	out := map[int][]mark.Box{}
	total := d.Pages()
	where, err := tool.PageList(first(a.pages, "1"), total)
	if err != nil {
		return nil, err
	}
	for _, s := range a.boxes {
		b, err := boxOf(s)
		if err != nil {
			return nil, err
		}
		for _, p := range where {
			pages, _ := f.Pages()
			if w, h := pages[p].Size(); b.X >= w || b.Y >= h || b.X+b.W <= 0 || b.Y+b.H <= 0 {
				return nil, fmt.Errorf("the area %s is outside page %d, which is %.0f × %.0f points", s, p+1, w, h)
			}
			out[p] = append(out[p], b)
		}
	}
	if where, err = tool.PageList(first(a.pages, "1-"), total); err != nil {
		return nil, err
	}
	for _, words := range a.words {
		if strings.TrimSpace(words) == "" {
			return nil, misuse("--find needs some words")
		}
		found := 0
		for _, p := range where {
			boxes, n, err := tool.Find(d, f, p, words, a.matchCase)
			if err != nil {
				return nil, err
			}
			if n > 0 && len(boxes) == 0 {
				return nil, fmt.Errorf("%q is on page %d, but its position couldn't be worked out. Use --box", words, p+1)
			}
			found += n
			out[p] = append(out[p], boxes...)
		}
		if found == 0 {
			return nil, fmt.Errorf("%q wasn't found, so nothing was saved. Words in photos and scans can't be found: use --box for those", words)
		}
		note("Found %q %s.", words, map[bool]string{true: "once", false: count(found, "time")}[found == 1])
	}
	return out, nil
}

func highlight(c *context) error {
	c.saves()
	c.passwords()
	a, ink := c.areas(), c.String("color", "yellow", "")
	files, err := c.read(1, 1)
	if err != nil {
		return err
	}
	colour, err := colorOf(*ink)
	if err != nil {
		return err
	}
	f, plain, err := c.open(files[0])
	if err != nil {
		return err
	}
	d, err := view.Open(plain, "")
	if err != nil {
		return err
	}
	defer d.Close()
	found, err := a.find(f, d)
	if err != nil {
		return err
	}
	parts := tool.All(f)
	for p, boxes := range found {
		var marks []mark.Mark
		for _, b := range boxes {
			marks = append(marks, mark.Highlight{Box: b, Color: colour})
		}
		if len(marks) > 0 {
			put(f, parts, p, marks)
		}
	}
	c.lost(f, files[0])
	return c.assemble(parts, files[0], " (edited)")
}

func redact(c *context) error { return c.cover(color.Black) }
func erase(c *context) error  { return c.cover(color.White) }

func (c *context) cover(with color.Color) error {
	c.saves()
	c.passwords()
	a := c.areas()
	files, err := c.read(1, 1)
	if err != nil {
		return err
	}
	f, plain, err := c.open(files[0])
	if err != nil {
		return err
	}
	d, err := view.Open(plain, "")
	if err != nil {
		return err
	}
	defer d.Close()
	found, err := a.find(f, d)
	if err != nil {
		return err
	}
	parts := tool.All(f)
	for p, boxes := range found {
		if len(boxes) == 0 {
			continue
		}
		var covers []tool.Cover
		for _, b := range boxes {
			covers = append(covers, tool.Cover{Box: b, Color: with})
		}
		if parts[p].Picture, err = tool.Flatten(d, f, p, covers); err != nil {
			return err
		}
	}
	data, report, err := pdf.Assemble(parts)
	if err != nil {
		return err
	}
	if err := sameText(parts, data); err != nil {
		return err
	}
	check, err := view.Open(data, "")
	if err != nil {
		return err
	}
	defer check.Close()
	for i, p := range parts {
		if t, _ := check.Text(i); p.Picture != nil && strings.TrimSpace(t) != "" {
			return errors.New("the covered text could still be read, so nothing was saved")
		}
	}
	c.lost(f, files[0])
	if report.Attachments {
		note("Files attached to the original aren't in the new copy.")
	}
	out, err := c.save(data, files[0], " (edited)")
	if err != nil {
		return err
	}
	saved(out)
	if len(a.words) > 0 {
		words := slices.Clone(a.words)
		left, err := tool.Leftovers(data, words)
		if err != nil {
			return err
		}
		if left {
			note("Careful: the words are still in the file outside the page text, such as in the title, a bookmark, a comment or a form.")
			c.needsLook = true
		}
	}
	return c.finish()
}
