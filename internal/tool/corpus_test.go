package tool

import (
	"fmt"
	"image"
	"os"
	"strings"
	"testing"

	"github.com/srikary12/latchpdf-cli/internal/compress"
	"github.com/srikary12/latchpdf-cli/internal/pdf"
	"github.com/srikary12/latchpdf-cli/internal/view"
)

func pictures(t *testing.T, data []byte, password string) (out []*image.RGBA) {
	d, err := view.Open(data, password)
	if err != nil {
		t.Error(err)
		return nil
	}
	defer d.Close()
	for i := range min(d.Pages(), 6) {
		w, h, _ := d.Size(i)
		k := 300 / max(w, h, 1)
		m, err := d.Render(i, max(1, int(w*k)), max(1, int(h*k)))
		if err != nil {
			m = nil
		}
		out = append(out, m)
	}
	return
}

func apart(a, b []*image.RGBA) (worst float64) {
	if len(a) != len(b) {
		return 999
	}
	for i := range a {
		if a[i] == nil || b[i] == nil || len(a[i].Pix) != len(b[i].Pix) {
			if a[i] != b[i] {
				return 998
			}
			continue
		}
		sum := 0
		for j := range a[i].Pix {
			d := int(a[i].Pix[j]) - int(b[i].Pix[j])
			sum += max(d, -d)
		}
		worst = max(worst, float64(sum)/float64(max(1, len(a[i].Pix))))
	}
	return
}

// TestCorpus runs real files, listed one per line in the file named by LATCHPDF_CORPUS, through everything.
func TestCorpus(t *testing.T) {
	list, err := os.ReadFile(os.Getenv("LATCHPDF_CORPUS"))
	if err != nil {
		t.Skip("LATCHPDF_CORPUS isn't set")
	}
	good, skipped := 0, 0
	for _, path := range strings.Fields(strings.ReplaceAll(string(list), " ", "\x00")) {
		path = strings.ReplaceAll(path, "\x00", " ")
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		f, plain, err := Read(data, "")
		if err != nil {
			fmt.Println("UNREADABLE", path, err)
			skipped++
			continue
		}
		pages, _ := f.Pages()
		var parts []pdf.Part
		for i := range pages {
			parts = append(parts, pdf.Part{File: f, Page: i})
		}
		before := pictures(t, plain, "")
		merged, _, err := pdf.Assemble(parts)
		if err != nil {
			t.Error("ASSEMBLE", path, err)
			continue
		}
		if err := Same(plain, merged, ""); err != nil {
			t.Error("ASSEMBLED TEXT", path, err)
		}
		if d := apart(before, pictures(t, merged, "")); d > 0.01 {
			t.Error("ASSEMBLED LOOK", path, d)
		}
		locked, _, err := pdf.Rewrite(f, pdf.Changes{Password: "Secret 1"})
		if err != nil {
			t.Error("LOCK", path, err)
			continue
		}
		if err := Same(plain, locked, "Secret 1"); err != nil {
			t.Error("LOCKED TEXT", path, err)
		}
		if _, err := view.Open(locked, "wrong"); err != view.ErrPassword {
			t.Error("LOCKED OPENS", path, err)
		}
		c, err := compress.New(plain, f)
		if err != nil {
			t.Error("COMPRESS", path, err)
			continue
		}
		r, err := c.To(compress.Balanced)
		if err != nil {
			t.Error("COMPRESS", path, err)
			continue
		}
		if err := Same(plain, r.Data, ""); err != nil {
			t.Error("COMPRESSED TEXT", path, err)
		}
		if d := apart(before, pictures(t, r.Data, "")); d > 3 {
			t.Error("COMPRESSED LOOK", path, d)
		}
		good++
	}
	fmt.Println("good", good, "unreadable", skipped)
}
