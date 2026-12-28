package tool

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/srikary12/latchpdf-cli/internal/compress"
	"github.com/srikary12/latchpdf-cli/internal/pdf"
	"github.com/srikary12/latchpdf-cli/internal/sign"
)

// TestDamage breaks files in random ways. Nothing may crash or hang, whatever the result. Set
// LATCHPDF_DAMAGE to a folder of PDFs and it runs for 50 seconds instead of a moment.
func TestDamage(t *testing.T) {
	dir, long := os.Getenv("LATCHPDF_DAMAGE"), 2*time.Second
	if dir != "" {
		long = 50 * time.Second
	} else {
		dir = "testdata"
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.pdf"))
	if len(files) == 0 {
		t.Fatal("no files")
	}
	var all [][]byte
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil && len(b) < 300_000 {
			all = append(all, b)
		}
	}
	words := []string{"/Kids", "/Length", "/Parent", "0 R", "<<", ">>", "[", "]", "stream", "endstream", "/W", "/Prev", "obj", "99999999999", "-1", "/Contents", "/ByteRange"}
	until := time.Now().Add(long)
	n, opened := 0, 0
	for ; time.Now().Before(until); n++ {
		b := append([]byte{}, all[rand.IntN(len(all))]...)
		for range 1 + rand.IntN(8) {
			at := rand.IntN(len(b))
			switch rand.IntN(5) {
			case 0:
				b[at] = byte(rand.IntN(256))
			case 1:
				copy(b[at:], words[rand.IntN(len(words))])
			case 2:
				b = b[:max(20, len(b)-rand.IntN(200))]
				at = min(at, len(b)-1)
			case 3:
				if b[at] >= '0' && b[at] <= '9' {
					b[at] = byte('0' + rand.IntN(10))
				}
			case 4:
				from := rand.IntN(len(b))
				copy(b[at:min(len(b), at+40)], b[from:])
			}
		}
		began := time.Now()
		func() {
			defer func() {
				if r := recover(); r != nil {
					path := filepath.Join(os.TempDir(), "latchpdf-damage.pdf")
					os.WriteFile(path, b, 0o600)
					t.Fatalf("crashed on %s: %v", path, r)
				}
			}()
			sign.Check(b, sign.Trust{})
			f, err := pdf.Open(b)
			if err != nil || f.IsEncrypted() {
				return
			}
			opened++
			f.HasSignatures()
			if p, err := f.Pages(); err == nil {
				var parts []pdf.Part
				for i := range min(len(p), 20) {
					parts = append(parts, pdf.Part{File: f, Page: i}, pdf.Part{File: f, Page: i})
				}
				pdf.Assemble(parts)
			}
			compress.New(b, f)
		}()
		if d := time.Since(began); d > 5*time.Second {
			t.Errorf("took %v", d)
		}
	}
	t.Logf("%d damaged files, %d of them still readable", n, opened)
}
