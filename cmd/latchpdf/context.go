package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/term"

	"github.com/srikary12/latchpdf-cli/internal/mark"
	"github.com/srikary12/latchpdf-cli/internal/pdf"
	"github.com/srikary12/latchpdf-cli/internal/tool"
	"github.com/srikary12/latchpdf-cli/internal/view"
)

// context is one run of a command: its options, files and passwords.
type context struct {
	*flag.FlagSet
	command *command
	raw     []string

	output, folder string
	force          bool

	passwordFile  string
	passwordStdin bool
	password      *string // once known
	needsLook     bool
}

func newContext(c *command, args []string) *context {
	f := flag.NewFlagSet(c.name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	return &context{FlagSet: f, command: c, raw: args}
}

func (c *context) saves() {
	c.StringVar(&c.output, "output", "", "")
	c.StringVar(&c.output, "o", "", "")
	c.StringVar(&c.folder, "folder", "", "")
	c.BoolVar(&c.force, "force", false, "")
}

func (c *context) passwords() {
	c.StringVar(&c.passwordFile, "password-file", "", "")
	c.BoolVar(&c.passwordStdin, "password-stdin", false, "")
}

// read parses options, which may come before, between or after the files.
func (c *context) read(least, most int) ([]string, error) {
	var out []string
	rest := c.raw
	for {
		if err := c.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usageError{strings.Replace(err.Error(), "flag provided but not defined: -", "there's no option called --", 1)}
		}
		used := len(rest) - c.NArg()
		rest = c.Args()
		if len(rest) == 0 {
			break
		}
		if used > 0 && c.raw != nil && lastWas(c.raw, rest, "--") {
			out = append(out, rest...)
			break
		}
		out, rest = append(out, rest[0]), rest[1:]
	}
	if len(out) < least {
		return nil, misuse("%s is missing", strings.Fields(c.command.args)[min(len(out), len(strings.Fields(c.command.args))-1)])
	}
	if most >= 0 && len(out) > most {
		return nil, misuse("%q wasn't expected", out[most])
	}
	if c.output != "" && c.folder != "" {
		return nil, misuse("use either --output or --folder, not both")
	}
	if c.output != "" && most < 0 && len(out) > 1 && c.command.name != "merge" {
		return nil, misuse("--output is for one file. Use --folder for several")
	}
	if c.passwordStdin && c.passwordFile != "" {
		return nil, misuse("use either --password-file or --password-stdin, not both")
	}
	for _, x := range out {
		if x == "-" && c.passwordStdin {
			return nil, misuse("the file and the password can't both come from standard input")
		}
	}
	return out, nil
}

func lastWas(all, rest []string, word string) bool {
	i := len(all) - len(rest) - 1
	return i >= 0 && all[i] == word
}

func (c *context) was(name string) (found bool) {
	c.Visit(func(f *flag.Flag) { found = found || f.Name == name })
	return
}

func note(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) }

// Files

func load(path string) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(os.Stdin)
	}
	data, err := os.ReadFile(path)
	var p *os.PathError
	if errors.As(err, &p) {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s doesn't exist", path)
		}
		return nil, fmt.Errorf("%s couldn't be opened: %w", path, p.Err)
	}
	return data, err
}

// open reads a PDF, asking for its password if it needs one.
func (c *context) open(path string) (f *pdf.File, plain []byte, err error) {
	data, err := load(path)
	if err != nil {
		return nil, nil, err
	}
	f, plain, err = tool.Read(data, "")
	if errors.Is(err, view.ErrLocked) {
		var password string
		if password, err = c.secret("Password for "+name(path)+": ", false); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name(path), err)
		}
		f, plain, err = tool.Read(data, password)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", name(path), err)
	}
	return f, plain, nil
}

func name(path string) string {
	if path == "-" {
		return "standard input"
	}
	return filepath.Base(path)
}

var errNoPassword = errors.New("this needs a password. Use --password-file or --password-stdin")

// secret gets a password without ever taking it from the command line, where other programs could see it.
func (c *context) secret(question string, twice bool) (string, error) {
	if c.password != nil {
		return *c.password, nil
	}
	var line []byte
	var err error
	switch {
	case c.passwordFile != "":
		line, err = load(c.passwordFile)
	case c.passwordStdin:
		line, err = io.ReadAll(bufio.NewReader(os.Stdin))
	default:
		// The terminal itself, so this works when a file is piped in.
		tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if err != nil {
			return "", errNoPassword
		}
		defer tty.Close()
		ask := func(q string) (string, error) {
			fmt.Fprint(tty, q)
			b, err := term.ReadPassword(int(tty.Fd()))
			fmt.Fprintln(tty)
			return string(b), err
		}
		one, err := ask(question)
		if err != nil || !twice || one == "" {
			return one, err
		}
		two, err := ask("Type it again: ")
		if err == nil && one != two {
			err = errors.New("those passwords aren't the same")
		}
		return one, err
	}
	if err != nil {
		return "", err
	}
	line, _, _ = bytes.Cut(line, []byte("\n"))
	s := strings.TrimSuffix(string(line), "\r")
	c.password = &s
	return s, nil
}

// save writes a result next to the original, or where the user asked. It never replaces a file unless told to.
func (c *context) save(data []byte, original, suffix string) (string, error) {
	path := c.output
	if path == "-" {
		_, err := os.Stdout.Write(data)
		return "", err
	}
	if path == "" {
		if original == "-" {
			return "", misuse("say where to save it with --output")
		}
		base := filepath.Base(original)
		path = filepath.Join(filepath.Dir(original), strings.TrimSuffix(base, filepath.Ext(base))+suffix+".pdf")
		if c.folder != "" {
			if err := os.MkdirAll(c.folder, 0o755); err != nil {
				return "", err
			}
			path = filepath.Join(c.folder, filepath.Base(path))
		}
	}
	return path, write(path, data, c.force)
}

func write(path string, data []byte, force bool) error {
	taken := fmt.Errorf("%s already exists. Use --force to replace it, or --output to choose another name", path)
	old, err := os.Stat(path)
	if err == nil && !force {
		return taken
	}
	mode := os.FileMode(0o644)
	if err == nil {
		if !old.Mode().IsRegular() {
			return fmt.Errorf("%s isn't an ordinary file", path)
		}
		mode = old.Mode().Perm()
	}
	// Write it all somewhere else first, so a full disk can't leave half a file.
	dir, base := filepath.Split(path)
	tmp, err := os.CreateTemp(first(dir, "."), "."+base+"-*")
	if err != nil {
		return fmt.Errorf("%s couldn't be saved: %w", path, err)
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Chmod(mode), tmp.Sync(), tmp.Close()); err != nil {
		return fmt.Errorf("%s couldn't be saved: %w", path, err)
	}
	if force {
		return os.Rename(tmp.Name(), path)
	}
	// Unlike a rename, this fails if the file has appeared in the meantime.
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return taken
		}
		return os.Rename(tmp.Name(), path)
	}
	return nil
}

func first(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

// saved tells the user where a file went, on standard output so scripts can use it.
func saved(path string) {
	if path != "" {
		fmt.Println(path)
	}
}

func (c *context) finish() error {
	if c.needsLook {
		return exit(attention)
	}
	return nil
}

// Option values

type list []string

func (l *list) String() string     { return "" }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

func numbers(s string, want int, what string) ([]float64, error) {
	parts := strings.Split(s, ",")
	if len(parts) != want {
		return nil, misuse("%q isn't %s", s, what)
	}
	out := make([]float64, want)
	for i, p := range parts {
		n, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil || n != n || n < -1e6 || n > 1e6 {
			return nil, misuse("%q isn't %s", s, what)
		}
		out[i] = n
	}
	return out, nil
}

func point(s string) (mark.Point, error) {
	n, err := numbers(s, 2, "a position. Use X,Y in points, such as 72,100")
	if err != nil {
		return mark.Point{}, err
	}
	return mark.Point{X: n[0], Y: n[1]}, nil
}

func boxOf(s string) (mark.Box, error) {
	n, err := numbers(s, 4, "an area. Use X,Y,WIDTH,HEIGHT in points, such as 72,100,200,20")
	if err != nil {
		return mark.Box{}, err
	}
	if n[2] <= 0 || n[3] <= 0 {
		return mark.Box{}, misuse("the width and height in %q have to be more than 0", s)
	}
	return mark.Box{X: n[0], Y: n[1], W: n[2], H: n[3]}, nil
}

func colorOf(s string) (mark.Color, error) {
	switch s {
	case "black":
		return mark.Color{}, nil
	case "blue":
		return mark.Color{R: 0.05, G: 0.25, B: 0.75}, nil
	case "red":
		return mark.Color{R: 0.82, G: 0.1, B: 0.12}, nil
	case "green":
		return mark.Color{R: 0.05, G: 0.5, B: 0.25}, nil
	case "yellow":
		return mark.Color{R: 1, G: 0.85, B: 0}, nil
	}
	if n, err := strconv.ParseUint(strings.TrimPrefix(s, "#"), 16, 32); err == nil && len(s) == 7 && s[0] == '#' {
		return mark.Color{R: float64(n>>16) / 255, G: float64(n>>8&255) / 255, B: float64(n&255) / 255}, nil
	}
	return mark.Color{}, misuse("%q isn't a color. Use black, blue, red, green, yellow or a code such as #1a2b3c", s)
}

func size(n int) string {
	switch {
	case n >= 1_000_000:
		return strconv.FormatFloat(float64(n)/1e6, 'f', 1, 64) + " MB"
	case n >= 1000:
		return strconv.Itoa((n+500)/1000) + " KB"
	}
	return strconv.Itoa(n) + " bytes"
}

func count(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + one + "s"
}
