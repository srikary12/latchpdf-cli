// Command latchpdf unlocks, merges, edits, compresses, signs and checks PDFs without uploading them anywhere.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"
)

// Exit codes, also listed in the README.
const (
	failed    = 1
	attention = 2 // finished, but something needs a look
	bad       = 3 // a signature is false or its content was changed
	misused   = 64
)

var version = "0.1.0"

type exit int

func (e exit) Error() string { return "" }

type usageError struct{ message string }

func (e usageError) Error() string { return e.message }

func misuse(format string, a ...any) error { return usageError{fmt.Sprintf(format, a...)} }

type command struct {
	name, args, about, more string
	run                     func(c *context) error
}

var commands []*command

func init() {
	commands = []*command{
		{"info", "FILE...", "Show pages, size and protection", infoHelp, info},
		{"unlock", "FILE...", "Save copies without a password", unlockHelp, unlock},
		{"protect", "FILE...", "Save copies that need a password", protectHelp, protect},
		{"merge", "FILE[:PAGES]...", "Join PDFs and photos into one PDF", mergeHelp, merge},
		{"pages", "FILE", "Keep, remove or reorder pages", pagesHelp, pages},
		{"rotate", "FILE", "Turn pages", rotateHelp, rotate},
		{"text", "FILE WORDS", "Write on a page", textHelp, text},
		{"highlight", "FILE", "Highlight words or areas", highlightHelp, highlight},
		{"redact", "FILE", "Black out words or areas for good", redactHelp, redact},
		{"erase", "FILE", "White out words or areas for good", eraseHelp, erase},
		{"draw", "FILE", "Draw lines on a page", drawHelp, drawLines},
		{"compress", "FILE...", "Make PDFs smaller", compressHelp, compressFiles},
		{"sign", "FILE...", "Add your signature, a digital signature, or both", signHelp, signFiles},
		{"signatures", "list|add|delete", "Manage your handwritten signatures", signaturesHelp, signatures},
		{"certificates", "list|create|delete", "Manage your certificates for digital signatures", certificatesHelp, certificates},
		{"verify", "FILE...", "Check who signed a PDF and whether it changed", verifyHelp, verify},
		{"signers", "list|remember|forget", "Manage the signers you know", signersHelp, signers},
	}
}

func help(w io.Writer) {
	fmt.Fprint(w, "LatchPDF works on PDFs right here on your computer. Nothing is uploaded.\n\nUsage: latchpdf COMMAND [OPTIONS] FILES\n\n")
	for _, c := range commands {
		fmt.Fprintf(w, "  %-14s%s\n", c.name, c.about)
	}
	fmt.Fprint(w, "\nRun \"latchpdf help COMMAND\" for its options.\n")
}

func (c *command) help(w io.Writer) {
	fmt.Fprintf(w, "%s\n\nUsage: latchpdf %s [OPTIONS] %s\n\n%s\n", c.about, c.name, c.args, strings.Trim(c.more, "\n"))
}

func find(name string) *command {
	for _, c := range commands {
		if c.name == name {
			return c
		}
	}
	return nil
}

func main() { os.Exit(start(os.Args[1:])) }

func start(args []string) int {
	if len(args) == 0 {
		help(os.Stderr)
		return misused
	}
	switch args[0] {
	case "help", "-h", "--help", "-help":
		if len(args) > 1 {
			if c := find(args[1]); c != nil {
				c.help(os.Stdout)
				return 0
			}
			fmt.Fprintf(os.Stderr, "latchpdf: there's no command called %q\n", args[1])
			return misused
		}
		help(os.Stdout)
		return 0
	case "version", "--version", "-version":
		fmt.Println("latchpdf", version)
		return 0
	}
	c := find(args[0])
	if c == nil {
		fmt.Fprintf(os.Stderr, "latchpdf: there's no command called %q. Run \"latchpdf help\" to see them all\n", args[0])
		return misused
	}
	ctx := newContext(c, args[1:])
	err := func() (err error) {
		// Files can be damaged in ways nobody has seen before. Say so instead of printing a crash report.
		defer func() {
			if r := recover(); r != nil {
				if os.Getenv("LATCHPDF_DEBUG") != "" {
					fmt.Fprintln(os.Stderr, r, string(debug.Stack()))
				}
				err = errors.New("something went wrong inside LatchPDF. Please report it at https://github.com/srikary12/latchpdf-cli/issues, without attaching private files")
			}
		}()
		return c.run(ctx)
	}()
	var code exit
	var usage usageError
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		c.help(os.Stdout)
		return 0
	case errors.As(err, &code):
		return int(code)
	case errors.As(err, &usage):
		fmt.Fprintf(os.Stderr, "latchpdf %s: %s\nRun \"latchpdf help %s\" for its options.\n", c.name, usage.message, c.name)
		return misused
	}
	fmt.Fprintf(os.Stderr, "latchpdf: %s\n", err)
	return failed
}
