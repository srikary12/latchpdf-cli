// Package tool does what the commands ask, on files in memory.
package tool

import (
	"errors"
	"fmt"
	"slices"

	"github.com/srikary12/latchpdf-cli/internal/pdf"
	"github.com/srikary12/latchpdf-cli/internal/view"
)

// Read opens a PDF. If it's protected or damaged, the result is a plain, repaired copy.
func Read(data []byte, password string) (f *pdf.File, plain []byte, err error) {
	if f, err := pdf.Open(data); err == nil && !f.IsEncrypted() {
		if _, _, err := pdf.Rewrite(f, pdf.Changes{}); err == nil {
			if _, err := f.Pages(); err == nil {
				return f, data, nil
			}
		}
	}
	d, err := view.Open(data, password)
	if err != nil {
		return nil, nil, err
	}
	defer d.Close()
	if plain, err = d.Plain(); err != nil {
		return nil, nil, err
	}
	f, err = pdf.Open(plain)
	if err != nil {
		return nil, nil, err
	}
	if _, _, err := pdf.Rewrite(f, pdf.Changes{}); err != nil {
		return nil, nil, err
	}
	_, err = f.Pages()
	return f, plain, err
}

// Fingerprint is what must be the same after a file is rewritten: each page's size and text.
func Fingerprint(data []byte, password string) ([]string, error) {
	d, err := view.Open(data, password)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	out := make([]string, d.Pages())
	for i := range out {
		w, h, err := d.Size(i)
		if err != nil {
			return nil, err
		}
		text, _ := d.Text(i)
		out[i] = fmt.Sprintf("%.1f %.1f %s", w, h, text)
	}
	return out, nil
}

var ErrChanged = errors.New("this PDF couldn't be saved without changing what's in it, so nothing was saved")

// Same confirms that a rewritten file still says the same.
func Same(old, new []byte, password string) error {
	a, err := Fingerprint(old, "")
	if err != nil {
		return err
	}
	b, err := Fingerprint(new, password)
	if err != nil {
		return err
	}
	if !slices.Equal(a, b) {
		return ErrChanged
	}
	return nil
}
