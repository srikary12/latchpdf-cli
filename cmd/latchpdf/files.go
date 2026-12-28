package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/srikary12/latchpdf-cli/internal/compress"
	"github.com/srikary12/latchpdf-cli/internal/pdf"
	"github.com/srikary12/latchpdf-cli/internal/tool"
	"github.com/srikary12/latchpdf-cli/internal/view"
)

const saveHelp = `
  -o, --output PATH   Save here. Use - for standard output
      --folder PATH   Save into this folder instead
      --force         Replace a file that already exists`

const passwordHelp = `
      --password-file PATH   Read the password from the first line of a file
      --password-stdin       Read the password from standard input
Without these, you're asked for it. Passwords aren't accepted as plain options, because other
programs on this computer can see those.`

const infoHelp = `
      --json          Print details for scripts` + passwordHelp

func info(c *context) error {
	asJSON := c.Bool("json", false, "")
	c.passwords()
	files, err := c.read(1, -1)
	if err != nil {
		return err
	}
	type page struct {
		Width  float64 `json:"width"`
		Height float64 `json:"height"`
	}
	type details struct {
		File       string `json:"file"`
		Bytes      int    `json:"bytes"`
		Protected  bool   `json:"needsPassword"`
		Pages      []page `json:"pages"`
		Title      string `json:"title,omitempty"`
		Signatures int    `json:"digitalSignatures"`
	}
	all := []details{}
	for _, path := range files {
		data, err := load(path)
		if err != nil {
			return err
		}
		d := details{File: path, Bytes: len(data)}
		f, _, err := tool.Read(data, "")
		if errors.Is(err, view.ErrLocked) {
			d.Protected = true
			password, err2 := c.secret("Password for "+name(path)+": ", false)
			if err2 != nil {
				return fmt.Errorf("%s: %w", name(path), err2)
			}
			f, _, err = tool.Read(data, password)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name(path), err)
		}
		list, _ := f.Pages()
		for _, p := range list {
			w, h := p.Size()
			d.Pages = append(d.Pages, page{w, h})
		}
		d.Title = strings.TrimSpace(pdf.Text(f.Resolve(f.Dict(f.Trailer["Info"])["Title"])))
		signed, _ := f.SignatureFields()
		d.Signatures = len(signed)
		all = append(all, d)
	}
	if *asJSON {
		return printJSON(all)
	}
	for i, d := range all {
		if i > 0 {
			fmt.Println()
		}
		fmt.Printf("%s\n  %s, %s\n", clean(d.File), count(len(d.Pages), "page"), size(d.Bytes))
		if d.Title != "" {
			fmt.Printf("  Title: %s\n", clean(d.Title))
		}
		for i := 0; i < len(d.Pages); {
			j := i
			for j < len(d.Pages) && d.Pages[j] == d.Pages[i] {
				j++
			}
			which := "Page " + strconv.Itoa(i+1)
			if j-i > 1 {
				which = fmt.Sprintf("Pages %d-%d", i+1, j)
			}
			fmt.Printf("  %s: %.0f × %.0f points\n", which, d.Pages[i].Width, d.Pages[i].Height)
			i = j
		}
		if d.Protected {
			fmt.Println("  Needs a password to open")
		}
		if d.Signatures > 0 {
			fmt.Printf("  %s. Check with \"latchpdf verify\"\n", count(d.Signatures, "digital signature"))
		}
	}
	return nil
}

func printJSON(v any) error {
	e := json.NewEncoder(os.Stdout)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

// clean stops text from a file from controlling the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r >= 127 && r < 160 || r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069 {
			return ' '
		}
		return r
	}, s)
}

func (c *context) lost(f *pdf.File, path string) {
	if f.HasSignatures() {
		note("%s was digitally signed. The new copy doesn't keep that signature.", name(path))
	}
}

const unlockHelp = `
Saves "NAME (unlocked).pdf" next to each file. You need to know the password.
` + saveHelp + passwordHelp

func unlock(c *context) error {
	c.saves()
	c.passwords()
	files, err := c.read(1, -1)
	if err != nil {
		return err
	}
	for _, path := range files {
		data, err := load(path)
		if err != nil {
			return err
		}
		if f, err := pdf.Open(data); err == nil && !f.IsEncrypted() {
			note("%s has no password.", name(path))
			continue
		}
		f, plain, err := c.openData(data, path)
		if err != nil {
			return err
		}
		tidy, _, err := pdf.Rewrite(f, pdf.Changes{})
		if err != nil {
			return err
		}
		if err := tool.Same(plain, tidy, ""); err != nil {
			return err
		}
		c.lost(f, path)
		out, err := c.save(tidy, path, " (unlocked)")
		if err != nil {
			return err
		}
		saved(out)
	}
	return nil
}

func (c *context) openData(data []byte, path string) (*pdf.File, []byte, error) {
	f, plain, err := tool.Read(data, "")
	if errors.Is(err, view.ErrLocked) {
		password, err2 := c.secret("Password for "+name(path)+": ", false)
		if err2 != nil {
			return nil, nil, fmt.Errorf("%s: %w", name(path), err2)
		}
		f, plain, err = tool.Read(data, password)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", name(path), err)
	}
	return f, plain, nil
}

const protectHelp = `
Saves "NAME (protected).pdf" next to each file, encrypted with AES-256. There's no way to open it if
you forget the password.
` + saveHelp + passwordHelp

func protect(c *context) error {
	c.saves()
	c.passwords()
	files, err := c.read(1, -1)
	if err != nil {
		return err
	}
	password := ""
	for _, path := range files {
		data, err := load(path)
		if err != nil {
			return err
		}
		f, plain, err := tool.Read(data, "")
		if errors.Is(err, view.ErrLocked) {
			return fmt.Errorf("%s already has a password. Unlock it first", name(path))
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name(path), err)
		}
		if password == "" {
			if password, err = c.secret("New password: ", true); err != nil {
				return err
			}
			if password == "" {
				return errors.New("the password can't be empty")
			}
		}
		locked, _, err := pdf.Rewrite(f, pdf.Changes{Password: password})
		if err != nil {
			return err
		}
		if err := tool.Same(plain, locked, password); err != nil {
			return err
		}
		if _, err := view.Open(locked, ""); !errors.Is(err, view.ErrLocked) {
			return errors.New("the protected copy didn't pass its own check, so nothing was saved")
		}
		c.lost(f, path)
		out, err := c.save(locked, path, " (protected)")
		if err != nil {
			return err
		}
		saved(out)
	}
	return nil
}

const mergeHelp = `
Joins files in the order given. Photos (JPEG, PNG, GIF, TIFF, BMP, WebP) become pages of their own.
Add a list to use only some pages, in any order: contract.pdf:1-3,5 or scan.pdf:8-
` + saveHelp + passwordHelp

func merge(c *context) error {
	c.saves()
	c.passwords()
	files, err := c.read(1, -1)
	if err != nil {
		return err
	}
	opened := map[string]*pdf.File{}
	var parts []pdf.Part
	source := ""
	for _, arg := range files {
		path, pages := arg, ""
		if _, err := os.Stat(arg); err != nil {
			if i := strings.LastIndex(arg, ":"); i > 0 && strings.Trim(arg[i+1:], "0123456789-, ") == "" && i+1 < len(arg) {
				path, pages = arg[:i], arg[i+1:]
			}
		}
		if source == "" {
			source = path
		}
		f := opened[path]
		if f == nil {
			data, err := load(path)
			if err != nil {
				return err
			}
			head := data[:min(len(data), 1024)]
			if !strings.Contains(string(head), "%PDF-") {
				p, err := tool.PhotoPage(data)
				if err != nil {
					return fmt.Errorf("%s: %w", name(path), err)
				}
				if pages != "" {
					return fmt.Errorf("%s is a picture, so it has no pages to choose from", name(path))
				}
				parts = append(parts, pdf.Part{Picture: p})
				continue
			}
			if f, _, err = c.openData(data, path); err != nil {
				return err
			}
			opened[path] = f
			c.lost(f, path)
		}
		whole := tool.All(f)
		if pages == "" {
			parts = append(parts, whole...)
			continue
		}
		list, err := tool.PageList(pages, len(whole))
		if err != nil {
			return fmt.Errorf("%s: %w", name(path), err)
		}
		for _, i := range list {
			parts = append(parts, whole[i])
		}
	}
	return c.assemble(parts, source, " (merged)")
}

// assemble saves pages as a new PDF and confirms their text survived.
func (c *context) assemble(parts []pdf.Part, path, suffix string) error {
	data, report, err := pdf.Assemble(parts)
	if err != nil {
		return err
	}
	if err := sameText(parts, data); err != nil {
		return err
	}
	if report.Attachments {
		note("Files attached to the original aren't in the new copy.")
	}
	out, err := c.save(data, path, suffix)
	if err != nil {
		return err
	}
	saved(out)
	return nil
}

func sameText(parts []pdf.Part, data []byte) error {
	after, err := view.Open(data, "")
	if err != nil {
		return err
	}
	defer after.Close()
	if after.Pages() != len(parts) {
		return tool.ErrChanged
	}
	docs := map[*pdf.File]*view.Document{}
	defer func() {
		for _, d := range docs {
			d.Close()
		}
	}()
	for i, p := range parts {
		if p.File == nil || p.Picture != nil {
			continue
		}
		if docs[p.File] == nil {
			if docs[p.File], err = view.Open(p.File.Bytes, ""); err != nil {
				return err
			}
		}
		was, _ := docs[p.File].Text(p.Page)
		now, _ := after.Text(i)
		// Text written on the page comes last.
		if now != was && (p.Drawing == nil || !strings.HasPrefix(squeeze(now), squeeze(was))) {
			return tool.ErrChanged
		}
	}
	return nil
}

func squeeze(s string) string { return strings.Join(strings.Fields(s), "") }

const pagesHelp = `
      --keep LIST     Keep only these pages, in this order: 3,1-2,8-
      --remove LIST   Leave these pages out
` + saveHelp + passwordHelp

func pages(c *context) error {
	c.saves()
	c.passwords()
	keep, remove := c.String("keep", "", ""), c.String("remove", "", "")
	files, err := c.read(1, 1)
	if err != nil {
		return err
	}
	if (*keep == "") == (*remove == "") {
		return misuse("use either --keep or --remove")
	}
	f, _, err := c.open(files[0])
	if err != nil {
		return err
	}
	whole := tool.All(f)
	list, err := tool.PageList(first(*keep, *remove), len(whole))
	if err != nil {
		return err
	}
	var parts []pdf.Part
	if *keep != "" {
		for _, i := range list {
			parts = append(parts, whole[i])
		}
	} else {
		for i, p := range whole {
			if !slices.Contains(list, i) {
				parts = append(parts, p)
			}
		}
		if len(parts) == 0 {
			return errors.New("that would remove every page")
		}
	}
	c.lost(f, files[0])
	return c.assemble(parts, files[0], " (edited)")
}

const rotateHelp = `
      --by DEGREES    90 (clockwise), 180, 270 or -90
      --pages LIST    Which pages, such as 1-3,5. All if left out
` + saveHelp + passwordHelp

func rotate(c *context) error {
	c.saves()
	c.passwords()
	by, which := c.Int("by", 90, ""), c.String("pages", "", "")
	files, err := c.read(1, 1)
	if err != nil {
		return err
	}
	if *by%90 != 0 || *by%360 == 0 {
		return misuse("--by has to be 90, 180, 270 or -90")
	}
	f, _, err := c.open(files[0])
	if err != nil {
		return err
	}
	parts := tool.All(f)
	list, err := tool.PageList(first(*which, "1-"), len(parts))
	if err != nil {
		return err
	}
	for _, i := range list {
		parts[i].Turn = *by % 360
	}
	c.lost(f, files[0])
	return c.assemble(parts, files[0], " (edited)")
}

const compressHelp = `
      --quality LEVEL   high, balanced or small. Balanced if left out
      --size SIZE       Get under this size, such as 500KB or 2MB
Only pictures lose detail. Text, links and forms stay as they are. If a size can't be reached, the
smallest possible copy is saved and the exit code is 2.
` + saveHelp + passwordHelp

func compressFiles(c *context) error {
	c.saves()
	c.passwords()
	quality, target := c.String("quality", "", ""), c.String("size", "", "")
	files, err := c.read(1, -1)
	if err != nil {
		return err
	}
	if *quality != "" && *target != "" {
		return misuse("use either --quality or --size, not both")
	}
	level, ok := map[string]compress.Level{"high": compress.High, "": compress.Balanced, "balanced": compress.Balanced, "small": compress.Small}[*quality]
	if !ok {
		return misuse("%q isn't a quality. Use high, balanced or small", *quality)
	}
	limit := 0
	if *target != "" {
		if limit, err = bytesOf(*target); err != nil {
			return err
		}
	}
	for _, path := range files {
		data, err := load(path)
		if err != nil {
			return err
		}
		f, plain, err := c.openData(data, path)
		if err != nil {
			return err
		}
		if was, err := pdf.Open(data); err == nil && was.IsEncrypted() {
			note("The compressed copy of %s won't have a password.", name(path))
		}
		tool, err := compress.New(plain, f)
		if err != nil {
			return err
		}
		var r compress.Result
		if limit > 0 {
			r, err = tool.ToSize(limit)
		} else {
			r, err = tool.To(level)
		}
		if err != nil {
			return err
		}
		if err := same(plain, r); err != nil {
			return err
		}
		if !r.Unchanged {
			c.lost(f, path)
		}
		out, err := c.save(r.Data, path, " (compressed)")
		if err != nil {
			return err
		}
		saved(out)
		switch {
		case r.Unchanged && r.Reached && limit > 0:
			note("%s is already under %s, so the copy is the same.", name(path), size(limit))
		case r.Unchanged:
			note("%s is already as small as it can go, so the copy is the same.", name(path))
		case len(r.Data)*100 > len(data)*99:
			note("%s could only be made a little smaller: %s instead of %s.", name(path), size(len(r.Data)), size(len(data)))
		default:
			note("%s is now %s, %d%% smaller than %s.", name(path), size(len(r.Data)), 100-(len(r.Data)*100+len(data)/2)/len(data), size(len(data)))
		}
		if !r.Reached {
			note("It can't get under %s while keeping all the text and pages.", size(limit))
			c.needsLook = true
		}
	}
	return c.finish()
}

func same(plain []byte, r compress.Result) error {
	if r.Unchanged {
		return nil
	}
	return tool.Same(plain, r.Data, "")
}

func bytesOf(s string) (int, error) {
	t := strings.ToUpper(strings.ReplaceAll(s, " ", ""))
	unit := 1.0
	for end, n := range map[string]float64{"KB": 1e3, "MB": 1e6, "K": 1e3, "M": 1e6} {
		if x, ok := strings.CutSuffix(t, end); ok {
			t, unit = x, n
			break
		}
	}
	n, err := strconv.ParseFloat(t, 64)
	if err != nil || !(n*unit >= 1000 && n*unit < 1e12) || unit == 1 {
		return 0, misuse("%q isn't a size. Use something like 500KB or 2MB", s)
	}
	return int(n * unit), nil
}
