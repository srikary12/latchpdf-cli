// Package view draws pages and finds text with PDFium, the PDF engine in Chrome. It runs as WebAssembly,
// closed off from this computer's files and network, so a harmful PDF can't reach them.
package view

import (
	"errors"
	"image"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/enums"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"

	"github.com/srikary12/latchpdf-cli/internal/pdf"
)

var (
	ErrLocked   = errors.New("this PDF needs its password")
	ErrPassword = errors.New("that password doesn't open this file")
)

// Workers is how many pages can be drawn at once. Each can need a lot of memory, so only allow a few.
var Workers = min(4, runtime.NumCPU())

var (
	starting sync.Mutex
	pool     pdfium.Pool
	shared   *Engine
)

// An Engine does one thing at a time. Use several to work in parallel.
type Engine struct{ in pdfium.Pdfium }

func start() error {
	starting.Lock()
	defer starting.Unlock()
	if shared != nil {
		return nil
	}
	config := wazero.NewRuntimeConfig().WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling)
	// Preparing PDFium takes over a second, so keep the result for next time.
	if dir, err := os.UserCacheDir(); err == nil {
		dir = filepath.Join(dir, "latchpdf")
		if os.MkdirAll(dir, 0o700) == nil {
			if c, err := wazero.NewCompilationCacheWithDir(dir); err == nil {
				config = config.WithCompilationCache(c)
			}
		}
	}
	p, err := webassembly.Init(webassembly.Config{MaxTotal: Workers + 1, RuntimeConfig: config,
		FSConfig: wazero.NewFSConfig(), Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		return err
	}
	in, err := p.GetInstance(time.Minute)
	if err != nil {
		return err
	}
	pool, shared = p, &Engine{in}
	return nil
}

// NewEngine waits until fewer than Workers others are in use.
func NewEngine() (*Engine, error) {
	if err := start(); err != nil {
		return nil, err
	}
	in, err := pool.GetInstance(time.Hour)
	if err != nil {
		return nil, err
	}
	return &Engine{in}, nil
}

func (e *Engine) Close() { e.in.Close() }

// Open uses the shared engine.
func Open(data []byte, password string) (*Document, error) {
	if err := start(); err != nil {
		return nil, err
	}
	return shared.Open(data, password)
}

type Document struct {
	in   pdfium.Pdfium
	doc  references.FPDF_DOCUMENT
	data []byte
}

func (e *Engine) Open(data []byte, password string) (*Document, error) {
	r := &requests.OpenDocument{File: &data}
	if password != "" {
		r.Password = &password
	}
	d, err := e.in.OpenDocument(r)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "password") {
			if password == "" {
				return nil, ErrLocked
			}
			return nil, ErrPassword
		}
		return nil, pdf.ErrDamaged
	}
	return &Document{e.in, d.Document, data}, nil
}

func (d *Document) Close() {
	d.in.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: d.doc})
}

func (d *Document) Pages() int {
	r, err := d.in.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: d.doc})
	if err != nil {
		return 0
	}
	return r.PageCount
}

// Plain is the document without its password, and with any damage repaired.
func (d *Document) Plain() ([]byte, error) {
	r, err := d.in.FPDF_SaveAsCopy(&requests.FPDF_SaveAsCopy{Document: d.doc, Flags: requests.SaveFlagRemoveSecurity})
	if err != nil || r.FileBytes == nil {
		return nil, errors.New("the PDF couldn't be created")
	}
	return *r.FileBytes, nil
}

func (d *Document) page(i int) requests.Page {
	return requests.Page{ByIndex: &requests.PageByIndex{Document: d.doc, Index: i}}
}

// Render draws a page as displayed, including filled-in forms and notes.
func (d *Document) Render(page, width, height int) (*image.RGBA, error) {
	r, err := d.in.RenderPageInPixels(&requests.RenderPageInPixels{Page: d.page(page), Width: width, Height: height,
		RenderFlags: enums.FPDF_RENDER_FLAG_ANNOT, RenderForm: true, Document: &d.doc})
	if err != nil {
		return nil, err
	}
	defer r.CleanupFunc()
	in := r.Result.Image
	out := image.NewRGBA(in.Rect)
	copy(out.Pix, in.Pix)
	return out, nil
}

func (d *Document) Text(page int) (string, error) {
	r, err := d.in.GetPageText(&requests.GetPageText{Page: d.page(page)})
	if err != nil {
		return "", err
	}
	return r.Text, nil
}

// Find returns the boxes around each match on a page, as left, bottom, right, top in the page's own coordinates.
func (d *Document) Find(page int, words string, matchCase bool) (found [][][4]float64, err error) {
	t, err := d.in.FPDFText_LoadPage(&requests.FPDFText_LoadPage{Page: d.page(page)})
	if err != nil {
		return nil, err
	}
	defer d.in.FPDFText_ClosePage(&requests.FPDFText_ClosePage{TextPage: t.TextPage})
	var flags requests.FPDFText_FindStartFlag
	if matchCase {
		flags = 1
	}
	s, err := d.in.FPDFText_FindStart(&requests.FPDFText_FindStart{TextPage: t.TextPage, Find: words, Flags: flags})
	if err != nil {
		return nil, err
	}
	defer d.in.FPDFText_FindClose(&requests.FPDFText_FindClose{Search: s.Search})
	for len(found) < 100_000 {
		n, err := d.in.FPDFText_FindNext(&requests.FPDFText_FindNext{Search: s.Search})
		if err != nil {
			return nil, err
		}
		if !n.GotMatch {
			return found, nil
		}
		at, err := d.in.FPDFText_GetSchResultIndex(&requests.FPDFText_GetSchResultIndex{Search: s.Search})
		if err != nil {
			return nil, err
		}
		count, err := d.in.FPDFText_GetSchCount(&requests.FPDFText_GetSchCount{Search: s.Search})
		if err != nil {
			return nil, err
		}
		rects, err := d.in.FPDFText_CountRects(&requests.FPDFText_CountRects{TextPage: t.TextPage, StartIndex: at.Index, Count: count.Count})
		if err != nil {
			return nil, err
		}
		var one [][4]float64
		for i := range rects.Count {
			r, err := d.in.FPDFText_GetRect(&requests.FPDFText_GetRect{TextPage: t.TextPage, Index: i})
			if err != nil {
				return nil, err
			}
			one = append(one, [4]float64{r.Left, r.Bottom, r.Right, r.Top})
		}
		found = append(found, one)
	}
	return found, nil
}

// Size of a page as displayed, in points.
func (d *Document) Size(page int) (w, h float64, err error) {
	r, err := d.in.GetPageSize(&requests.GetPageSize{Page: d.page(page)})
	if err != nil {
		return 0, 0, err
	}
	return r.Width, r.Height, nil
}
