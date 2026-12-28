package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/srikary12/latchpdf-cli/internal/view"
)

// The tests run the real program: this test binary, acting as latchpdf.
func TestMain(m *testing.M) {
	if os.Getenv("LATCHPDF_AS_PROGRAM") != "" {
		os.Exit(start(os.Args[1:]))
	}
	os.Exit(m.Run())
}

type desk struct {
	*testing.T
	dir string
}

func newDesk(t *testing.T) *desk {
	d := &desk{t, t.TempDir()}
	for _, n := range []string{"rich", "locked", "turn90", "app-signed"} {
		b, err := os.ReadFile("../../internal/tool/testdata/" + n + ".pdf")
		if err != nil {
			t.Fatal(err)
		}
		d.put(n+".pdf", b)
	}
	d.put("pw", []byte("test pw\n"))
	d.put("wrong", []byte("nope\n"))
	return d
}

func (d *desk) path(n string) string { return filepath.Join(d.dir, n) }

func (d *desk) put(n string, b []byte) {
	if err := os.WriteFile(d.path(n), b, 0o600); err != nil {
		d.Fatal(err)
	}
}

func (d *desk) get(n string) []byte {
	d.Helper()
	b, err := os.ReadFile(d.path(n))
	if err != nil {
		d.Fatal(err)
	}
	return b
}

// run expects an exit code and returns what was printed.
func (d *desk) run(want int, args ...string) (out, errs string) {
	d.Helper()
	return d.pipe(nil, want, args...)
}

func (d *desk) pipe(in []byte, want int, args ...string) (string, string) {
	d.Helper()
	c := exec.Command(os.Args[0], args...)
	c.Dir, c.Stdin = d.dir, bytes.NewReader(in)
	c.Env = append(os.Environ(), "LATCHPDF_AS_PROGRAM=1", "LATCHPDF_DEBUG=1", "LATCHPDF_HOME="+d.path("home"))
	var out, errs bytes.Buffer
	c.Stdout, c.Stderr = &out, &errs
	c.Run()
	if got := c.ProcessState.ExitCode(); got != want {
		d.Fatalf("%v: exit %d, not %d\n%s%s", args, got, want, out.String(), errs.String())
	}
	return out.String(), errs.String()
}

func (d *desk) texts(n, password string) string {
	d.Helper()
	doc, err := view.Open(d.get(n), password)
	if err != nil {
		d.Fatal(n, err)
	}
	defer doc.Close()
	var all []string
	for i := range doc.Pages() {
		t, _ := doc.Text(i)
		all = append(all, strings.Join(strings.Fields(t), " "))
	}
	return strings.Join(all, "|")
}

func (d *desk) is(got, want string) {
	d.Helper()
	if got != want {
		d.Errorf("got  %q\nwant %q", got, want)
	}
}

func (d *desk) has(got, want string) {
	d.Helper()
	if !strings.Contains(got, want) {
		d.Errorf("%q isn't in %q", want, got)
	}
}

func TestPasswords(t *testing.T) {
	d := newDesk(t)
	out, _ := d.run(0, "unlock", "locked.pdf", "--password-file", "pw")
	d.is(strings.TrimSpace(out), "locked (unlocked).pdf")
	d.is(d.texts("locked (unlocked).pdf", ""), "ALPHA one|BETA two|GAMMA secret")
	_, e := d.run(1, "unlock", "locked.pdf", "--password-file", "wrong", "-o", "x.pdf")
	d.has(e, "doesn't open this file")
	_, e = d.run(1, "unlock", "locked.pdf", "--password-file", "pw")
	d.has(e, "already exists")
	d.pipe([]byte("test pw"), 0, "unlock", "locked.pdf", "--password-stdin", "--force")
	d.run(misused, "unlock", "locked.pdf", "--password", "test pw")

	d.run(0, "protect", "rich.pdf", "--password-file", "pw", "-o", "p.pdf")
	d.is(d.texts("p.pdf", "test pw"), "ALPHA one|BETA two|GAMMA secret")
	if _, err := view.Open(d.get("p.pdf"), ""); err != view.ErrLocked {
		t.Error("the protected copy opens without a password")
	}
	for _, secret := range []string{"Chapter", "Filled", "example.com"} {
		if bytes.Contains(d.get("p.pdf"), []byte(secret)) {
			t.Errorf("%q can be read in the protected copy", secret)
		}
	}
	d.put("odd", []byte("пароль"))
	_, e = d.run(1, "protect", "rich.pdf", "--password-file", "odd", "-o", "q.pdf")
	d.has(e, "plain English letters")
}

func TestPages(t *testing.T) {
	d := newDesk(t)
	m := image.NewRGBA(image.Rect(0, 0, 300, 200))
	for i := range m.Pix {
		m.Pix[i] = 200
	}
	var b bytes.Buffer
	jpeg.Encode(&b, m, nil)
	d.put("photo.jpg", b.Bytes())
	d.run(0, "merge", "rich.pdf:3,1", "photo.jpg", "turn90.pdf", "-o", "m.pdf")
	d.is(d.texts("m.pdf", ""), "GAMMA secret|ALPHA one||Find me here|Second")
	out, _ := d.run(0, "merge", "rich.pdf", "rich.pdf")
	d.is(strings.TrimSpace(out), "rich (merged).pdf")
	d.run(0, "pages", "rich.pdf", "--remove", "2", "-o", "a.pdf")
	d.is(d.texts("a.pdf", ""), "ALPHA one|GAMMA secret")
	d.run(0, "pages", "--keep", "3-1", "rich.pdf", "-o", "b.pdf")
	d.is(d.texts("b.pdf", ""), "GAMMA secret|BETA two|ALPHA one")
	_, e := d.run(1, "pages", "rich.pdf", "--keep", "4", "-o", "c.pdf")
	d.has(e, "no page 4")
	d.run(1, "pages", "rich.pdf", "--remove", "1-", "-o", "c.pdf")
	d.run(0, "rotate", "rich.pdf", "--by", "90", "--pages", "2", "-o", "r.pdf")
	out, _ = d.run(0, "info", "r.pdf")
	d.has(out, "Page 2: 500 × 400")
	// One command's result can go straight into the next.
	piped, _ := d.run(0, "pages", "rich.pdf", "--keep", "2", "-o", "-")
	d.pipe([]byte(piped), 0, "rotate", "-", "-o", "piped.pdf")
	d.is(d.texts("piped.pdf", ""), "BETA two")
}

func (d *desk) pixel(n string, x, y int) color.RGBA {
	d.Helper()
	doc, err := view.Open(d.get(n), "")
	if err != nil {
		d.Fatal(err)
	}
	defer doc.Close()
	w, h, _ := doc.Size(0)
	m, err := doc.Render(0, int(math.Round(w)), int(math.Round(h)))
	if err != nil {
		d.Fatal(err)
	}
	return m.RGBAAt(x, y)
}

func TestMarks(t *testing.T) {
	d := newDesk(t)
	d.run(0, "text", "turn90.pdf", "Hello Wörld €5", "--at", "40,60", "-o", "t.pdf")
	d.has(d.texts("t.pdf", ""), "Hello Wörld €5")
	d.run(0, "draw", "turn90.pdf", "--line", "20,300 80,300", "--width", "10", "--color", "#ff0000", "-o", "l.pdf")
	if p := d.pixel("l.pdf", 50, 300); p != (color.RGBA{255, 0, 0, 255}) {
		t.Error("the line isn't where it should be", p)
	}
	d.run(0, "highlight", "turn90.pdf", "--box", "100,100,50,50", "-o", "h.pdf")
	if p := d.pixel("h.pdf", 125, 125); p.R < 250 || p.B > 200 {
		t.Error("the highlight isn't where it should be", p)
	}
	d.is(d.texts("h.pdf", ""), d.texts("turn90.pdf", ""))
	_, e := d.run(1, "redact", "turn90.pdf", "--find", "absent", "-o", "n.pdf")
	d.has(e, "wasn't found")
	d.run(1, "highlight", "turn90.pdf", "--box", "900,900,5,5", "-o", "n.pdf")

	d.run(0, "redact", "turn90.pdf", "--find", "FIND me", "-o", "x.pdf")
	d.is(d.texts("x.pdf", ""), "|Second")
	d.run(0, "erase", "turn90.pdf", "--box", "0,0,500,400", "-o", "e.pdf")
	if p := d.pixel("e.pdf", 250, 200); p.R < 250 {
		t.Error("the erased area isn't white", p)
	}
	_, e = d.run(attention, "redact", "rich.pdf", "--find", "secret", "-o", "y.pdf")
	d.has(e, "still in the file") // in a bookmark
	d.run(1, "text", "turn90.pdf", "नमस्ते", "--at", "1,1", "-o", "n.pdf")
}

func TestCompress(t *testing.T) {
	d := newDesk(t)
	m := image.NewRGBA(image.Rect(0, 0, 1600, 1200))
	for y := range 1200 {
		for x := range 1600 {
			m.Set(x, y, color.RGBA{uint8(x * y / 97), uint8(x ^ y), uint8(128 + 100*math.Sin(float64(x)/9)), 255})
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, m, &jpeg.Options{Quality: 95})
	d.put("photo.jpg", b.Bytes())
	d.run(0, "merge", "photo.jpg", "rich.pdf", "-o", "big.pdf")
	d.run(0, "compress", "big.pdf", "--size", "200KB")
	if n := len(d.get("big (compressed).pdf")); n > 200_000 || n < 100_000 {
		t.Error("the result is", n, "bytes")
	}
	d.is(d.texts("big (compressed).pdf", ""), "|ALPHA one|BETA two|GAMMA secret")
	_, e := d.run(attention, "compress", "big.pdf", "--size", "2KB", "-o", "tiny.pdf")
	d.has(e, "can't get under")
	d.run(misused, "compress", "big.pdf", "--size", "200")
}

func TestSignatures(t *testing.T) {
	d := newDesk(t)
	d.run(1, "sign", "rich.pdf", "--digital", "--password-file", "pw") // no certificate yet
	d.run(0, "certificates", "create", "Asha Test", "--email", "asha@example.com", "--password-file", "pw")
	for _, kind := range []string{"standard", "hybrid", "post-quantum"} {
		d.run(0, "sign", "rich.pdf", "--digital", "--type", kind, "--reason", "Testing", "--password-file", "pw", "-o", kind+".pdf")
		out, _ := d.run(0, "verify", kind+".pdf")
		d.has(out, "Signed by you, Asha Test")
		d.has(out, "Reason: Testing")
	}
	_, e := d.run(1, "sign", "rich.pdf", "--digital", "--password-file", "wrong", "-o", "no.pdf")
	d.has(e, "doesn't open this certificate")

	// A file signed by the app, then signed again here.
	d.run(attention, "verify", "rich.pdf")
	d.run(0, "sign", "app-signed.pdf", "--certificate", "asha test", "--password-file", "pw", "-o", "two.pdf")
	out, _ := d.run(attention, "verify", "two.pdf")
	d.has(out, "Only more signatures have been added since.")
	d.has(out, "Also signed with post-quantum security (ML-DSA-65)")

	changed := append(d.get("two.pdf"), "\n1 0 obj\n<<>>\nendobj\n"...)
	d.put("later.pdf", changed)
	out, _ = d.run(attention, "verify", "later.pdf")
	d.has(out, "Changed after App Signer signed")
	d.run(0, "verify", "later.pdf", "--save-signed", "1", "-o", "before.pdf")
	if !bytes.Equal(d.get("before.pdf"), d.get("app-signed.pdf")) {
		t.Error("the signed version isn't what was signed")
	}
	bent := d.get("app-signed.pdf")
	bent[700] ^= 1
	d.put("bent.pdf", bent)
	out, _ = d.run(bad, "verify", "bent.pdf")
	d.has(out, "The signed content was changed.")

	var all []struct{ Signatures []finding }
	out, _ = d.run(attention, "verify", "app-signed.pdf", "--json")
	if err := json.Unmarshal([]byte(out), &all); err != nil {
		t.Fatal(err)
	}
	_, e = d.run(1, "signers", "remember", "app-signed.pdf", "--fingerprint", "ABCD")
	d.has(e, "isn't the fingerprint")
	d.run(0, "signers", "remember", "app-signed.pdf", "--name", "Appy", "--fingerprint", all[0].Signatures[0].Fingerprint)
	out, _ = d.run(0, "verify", "app-signed.pdf")
	d.has(out, "Signed by Appy")
	d.run(0, "signers", "forget", "Appy")
	d.run(attention, "verify", "app-signed.pdf")

	d.run(0, "signatures", "add", "me", "--typed", "Asha Test")
	d.run(1, "signatures", "add", "me", "--typed", "Asha Test")
	d.run(0, "sign", "rich.pdf", "--at", "200,400", "--digital", "--password-file", "pw", "-o", "both.pdf")
	out, _ = d.run(0, "verify", "both.pdf")
	d.has(out, "Nothing has changed since it was signed.")
	d.run(1, "sign", "rich.pdf", "--at", "390,400", "-o", "no.pdf")
	d.run(0, "signatures", "delete", "me")
	d.run(0, "certificates", "delete", "Asha Test", "--force")
	out, _ = d.run(attention, "verify", "standard.pdf")
	d.has(out, "not confirmed")

	filepath.Walk(d.path("home"), func(p string, i os.FileInfo, err error) error {
		if err == nil && i.Mode().Perm()&0o077 != 0 {
			t.Errorf("others can read %s", p)
		}
		return nil
	})
}

func TestHelp(t *testing.T) {
	d := newDesk(t)
	out, _ := d.run(0, "help")
	for _, c := range commands {
		d.has(out, c.name)
		more, _ := d.run(0, "help", c.name)
		same, _ := d.run(0, c.name, "--help")
		d.is(same, more)
	}
	d.run(misused)
	d.run(misused, "nonsense")
	d.run(misused, "info")
	_, e := d.run(1, "info", "absent.pdf")
	d.has(e, "doesn't exist")
	d.put("not.pdf", []byte("hello"))
	d.run(1, "info", "not.pdf")
}
