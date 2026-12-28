package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"strings"
	"time"

	"github.com/srikary12/latchpdf-cli/internal/mark"
	"github.com/srikary12/latchpdf-cli/internal/pdf"
	"github.com/srikary12/latchpdf-cli/internal/sign"
	"github.com/srikary12/latchpdf-cli/internal/store"
	"github.com/srikary12/latchpdf-cli/internal/tool"
)

const signHelp = `
A signature people can see:
      --at X,Y             Where it goes (top left). Needed
      --signature NAME     One you saved with "latchpdf signatures add"
      --typed NAME         Or write this name in a handwriting font
      --image PATH         Or use a picture of a signature
      --page N             Which page. 1 if left out
      --width N            How wide, in points. Up to 160 if left out

A digital signature, which shows who signed and whether the file changes later:
      --digital            Use your certificate
      --certificate NAME   Which one, by name or the start of its fingerprint
      --p12 PATH           Or use a .p12 or .pfx file
      --type TYPE          standard: made for today's PDF apps
                           hybrid: the same, plus an ML-DSA-65 signature designed to withstand quantum
                             computers. LatchPDF checks that part and other apps ignore it. Used if
                             left out. Experimental
                           post-quantum: ML-DSA-65 alone. Most PDF apps can't check it yet. Experimental
      --reason TEXT        Such as "I approve this contract"

Signing only digitally keeps signatures already in the file.
` + placeHelp + saveHelp + `
      --password-file PATH   Read the certificate's password from the first line of a file
      --password-stdin       Read the certificate's password from standard input`

// ink decides which handwritten signature to use, if any.
func ink(s *store.Store, saved, typed, path, font string, color mark.Color) (image.Image, error) {
	switch {
	case typed != "":
		return mark.Typed(typed, font, color)
	case path != "":
		data, err := load(path)
		if err != nil {
			return nil, err
		}
		m, err := tool.Picture(data, 1600)
		if err == nil {
			m, err = mark.Lift(m)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name(path), err)
		}
		return m, nil
	}
	data, err := s.Signature(saved)
	if err != nil {
		return nil, err
	}
	m, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("this saved signature is damaged")
	}
	return m, nil
}

func signFiles(c *context) error {
	c.saves()
	c.passwords()
	at, page, width := c.String("at", "", ""), c.Int("page", 1, ""), c.Float64("width", 0, "")
	handwritten, typed, picture := c.String("signature", "", ""), c.String("typed", "", ""), c.String("image", "", "")
	digital, certificate, p12 := c.Bool("digital", false, ""), c.String("certificate", "", ""), c.String("p12", "", "")
	kind, reason := c.String("type", "hybrid", ""), c.String("reason", "", "")
	files, err := c.read(1, -1)
	if err != nil {
		return err
	}
	visible := *at != "" || *handwritten != "" || *typed != "" || *picture != ""
	isDigital := *digital || *certificate != "" || *p12 != ""
	switch {
	case !visible && !isDigital:
		return misuse("use --at to place a signature on the page, --digital to sign digitally, or both")
	case visible && *at == "":
		return misuse("say where the signature goes with --at X,Y")
	case !visible && (c.was("page") || c.was("width")):
		return misuse("--page and --width are for a signature on the page, which also needs --at")
	case !isDigital && (c.was("type") || *reason != "" || c.passwordFile != "" || c.passwordStdin):
		return misuse("--type, --reason and passwords are for digital signatures. Add --digital")
	case *certificate != "" && *p12 != "":
		return misuse("use either --certificate or --p12, not both")
	case *kind != "standard" && *kind != "hybrid" && *kind != "post-quantum":
		return misuse("%q isn't a type. Use standard, hybrid or post-quantum", *kind)
	case *kind == "post-quantum" && *p12 != "":
		return misuse("a .p12 file can only be used with --type standard or hybrid")
	}
	ways := 0
	for _, s := range []string{*handwritten, *typed, *picture} {
		if s != "" {
			ways++
		}
	}
	if ways > 1 {
		return misuse("use only one of --signature, --typed and --image")
	}
	s, err := store.Open()
	if err != nil {
		return err
	}
	var where mark.Point
	var look image.Image
	if visible {
		if where, err = point(*at); err != nil {
			return err
		}
		if c.was("width") && !(*width >= 1 && *width <= 10_000) {
			return misuse("--width has to be between 1 and 10000")
		}
		if look, err = ink(s, *handwritten, *typed, *picture, "", mark.Color{}); err != nil {
			return err
		}
	}
	var main, extra *sign.Signer
	if isDigital {
		if main, extra, err = c.signer(s, *certificate, *p12, *kind); err != nil {
			return err
		}
	}
	for _, path := range files {
		data, err := load(path)
		if err != nil {
			return err
		}
		if f, err := pdf.Open(data); err == nil && f.IsEncrypted() {
			return fmt.Errorf("%s: %w", name(path), pdf.ErrEncrypted)
		}
		f, plain, err := c.openData(data, path)
		if err != nil {
			return err
		}
		if visible {
			parts := tool.All(f)
			if *page < 1 || *page > len(parts) {
				return fmt.Errorf("%s has no page %d. It has %s", name(path), *page, count(len(parts), "page"))
			}
			pages, _ := f.Pages()
			w, h := pages[*page-1].Size()
			b := look.Bounds()
			iw, ih := float64(b.Dx()), float64(b.Dy())
			box := mark.Box{X: where.X, Y: where.Y}
			if *width > 0 {
				box.W, box.H = *width, *width*ih/iw
			} else {
				box.W = min(160, w/3)
				box.H = box.W * ih / iw
				if box.H > 70 {
					box.W, box.H = 70*iw/ih, 70
				}
			}
			if box.X < 0 || box.Y < 0 || box.X+box.W > w+0.5 || box.Y+box.H > h+0.5 {
				return fmt.Errorf("the signature would be partly off page %d of %s, which is %.0f × %.0f points. The signature is %.0f × %.0f", *page, name(path), w, h, box.W, box.H)
			}
			put(f, parts, *page-1, []mark.Mark{mark.Image{Box: box, Picture: look}})
			c.lost(f, path)
			var report pdf.Report
			if plain, report, err = pdf.Assemble(parts); err != nil {
				return err
			}
			if err := sameText(parts, plain); err != nil {
				return err
			}
			if report.Attachments {
				note("Files attached to the original aren't in the new copy.")
			}
		}
		if isDigital {
			if plain, err = sign.Sign(plain, main, extra, *reason); err != nil {
				return fmt.Errorf("%s: %w", name(path), err)
			}
		}
		out, err := c.save(plain, path, " (signed)")
		if err != nil {
			return err
		}
		saved(out)
	}
	return nil
}

func (c *context) signer(s *store.Store, certificate, p12, kind string) (main, extra *sign.Signer, err error) {
	if p12 != "" {
		data, err := load(p12)
		if err != nil {
			return nil, nil, err
		}
		password, err := c.secret("Password for "+name(p12)+": ", false)
		if err != nil {
			return nil, nil, err
		}
		if main, err = sign.OpenP12(data, password); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name(p12), err)
		}
		if kind == "hybrid" {
			extra, err = s.Companion(main, password)
		}
		return main, extra, err
	}
	i, err := s.Find(certificate)
	if err != nil {
		return nil, nil, err
	}
	password := ""
	if i.HasPassword {
		if password, err = c.secret("Password for your certificate “"+clean(i.Certificate.Name)+"”: ", false); err != nil {
			return nil, nil, err
		}
	}
	main, extra, err = i.Open(password)
	switch kind {
	case "standard":
		extra = nil
	case "post-quantum":
		main, extra = extra, nil
	}
	return main, extra, err
}

const signaturesHelp = `
list                     Show the names of your signatures
add NAME                 Save a signature under a name, from one of these:
      --typed TEXT         Written in a handwriting font
      --image PATH         A photo or scan of your signature on plain white paper
      --line "X,Y X,Y ..." Drawn through these points. Repeat for more strokes
      --font PATH          Font for --typed
      --width N            Line thickness for --line. 2 if left out
      --color COLOR        For --typed and --line. black if left out
      --force              Replace a signature with the same name
delete NAME              Delete one
`

func signatures(c *context) error {
	typed, picture, font := c.String("typed", "", ""), c.String("image", "", ""), c.String("font", "", "")
	var lines list
	c.Var(&lines, "line", "")
	width, colour := c.Float64("width", 2, ""), c.String("color", "black", "")
	c.BoolVar(&c.force, "force", false, "")
	args, err := c.read(1, 2)
	if err != nil {
		return err
	}
	s, err := store.Open()
	if err != nil {
		return err
	}
	if len(args) < 2 && args[0] != "list" {
		if args[0] != "add" && args[0] != "delete" {
			return misuse("use list, add or delete")
		}
		return misuse("the signature's name is missing")
	}
	switch args[0] {
	case "list":
		all, err := s.Signatures()
		if err != nil {
			return err
		}
		for _, n := range all {
			fmt.Println(clean(n))
		}
		if len(all) == 0 {
			note("You haven't saved any signatures yet.")
		}
		return nil
	case "delete":
		return s.DeleteSignature(args[1])
	case "add":
	default:
		return misuse("use list, add or delete")
	}
	ways := len(lines)
	if ways > 1 {
		ways = 1
	}
	if *typed != "" {
		ways++
	}
	if *picture != "" {
		ways++
	}
	if ways != 1 {
		return misuse("use one of --typed, --image and --line")
	}
	var m image.Image
	if len(lines) > 0 {
		strokes, err := linesOf(lines, *width, *colour)
		if err != nil {
			return err
		}
		if m, err = mark.Drawn(strokes); err != nil {
			return err
		}
	} else {
		k, err := colorOf(*colour)
		if err != nil {
			return err
		}
		if m, err = ink(s, "", *typed, *picture, *font, k); err != nil {
			return err
		}
	}
	data, err := mark.PNG(m)
	if err != nil {
		return err
	}
	return s.AddSignature(args[1], data, c.force)
}

const certificatesHelp = `
list                     Show your certificates and their fingerprints
create NAME              Make a certificate. Your name and email are visible in files you sign
      --email ADDRESS      Optional
      --no-password        Don't protect the key with a password. Anyone who can read your files could
                           then sign as you
delete NAME              Destroy one. Files you've already signed stay valid
      --force              Don't ask first

Keys stay in a private folder on this computer. Certificates made in the LatchPDF app are held by the
Mac's security chip and can't be used here.
` + passwordHelp

func certificates(c *context) error {
	c.passwords()
	email, open := c.String("email", "", ""), c.Bool("no-password", false, "")
	c.BoolVar(&c.force, "force", false, "")
	args, err := c.read(1, 2)
	if err != nil {
		return err
	}
	s, err := store.Open()
	if err != nil {
		return err
	}
	switch {
	case args[0] != "list" && args[0] != "create" && args[0] != "delete":
		return misuse("use list, create or delete")
	case args[0] != "list" && (len(args) < 2 || strings.TrimSpace(args[1]) == ""):
		return misuse("the name is missing")
	}
	switch args[0] {
	case "list":
		all, err := s.Identities()
		if err != nil {
			return err
		}
		for _, i := range all {
			describe(i)
		}
		if len(all) == 0 {
			note("You don't have a certificate yet. Create one with \"latchpdf certificates create\".")
		}
		return nil
	case "delete":
		i, err := s.Find(args[1])
		if err != nil {
			return err
		}
		if !c.force {
			yes, err := confirm(fmt.Sprintf("You won't be able to sign with “%s” again, and this can't be undone. Type yes to delete it: ", clean(i.Certificate.Name)))
			if err != nil {
				return err
			}
			if !yes {
				return errors.New("nothing was deleted")
			}
		}
		return s.Delete(i)
	}
	who := strings.TrimSpace(args[1])
	if len(who) > 200 || clean(who) != who {
		return misuse("that name can't be used")
	}
	if strings.ContainsFunc(*email, func(r rune) bool { return r <= 32 || r > 126 }) || len(*email) > 200 || *email != "" && !strings.Contains(*email, "@") {
		return misuse("%q isn't an email address that can go in a certificate", *email)
	}
	password := ""
	if !*open {
		if password, err = c.secret("Choose a password for this certificate: ", true); err != nil {
			return err
		}
		if password == "" {
			return errors.New("the password can't be empty. To go without one, use --no-password")
		}
	}
	i, err := s.Create(who, *email, password)
	if err != nil {
		return err
	}
	describe(i)
	return nil
}

func describe(i *store.Identity) {
	fmt.Println(clean(i.Certificate.Name))
	if i.Certificate.Email != "" {
		fmt.Println("  Email:", clean(i.Certificate.Email))
	}
	fmt.Println("  Fingerprint:", sign.Grouped(i.Certificate.Fingerprint()))
	fmt.Println("  Valid until:", i.Certificate.NotAfter.Local().Format("2 January 2006"))
	if !i.HasPassword {
		fmt.Println("  Not protected with a password")
	}
}

func confirm(question string) (bool, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false, errors.New("this needs a yes. Use --force to go ahead without being asked")
	}
	defer tty.Close()
	fmt.Fprint(tty, question)
	line, _ := bufio.NewReader(tty).ReadString('\n')
	return strings.TrimSpace(strings.ToLower(line)) == "yes", nil
}

const verifyHelp = `
      --json             Print the results for scripts
      --save-signed N    Save the file as it was when signature N was made
Exit codes: 0 every signature is fine and from someone you know or a trusted authority, 2 something
needs a look (not signed, signer not confirmed, or changed afterwards), 3 a signature is false or its
content was changed.
` + saveHelp

type finding struct {
	Verdict        sign.Verdict   `json:"verdict"`
	Summary        string         `json:"summary"`
	Details        []string       `json:"details"`
	Integrity      sign.Integrity `json:"integrity"`
	Later          sign.Later     `json:"addedLater"`
	Identity       sign.Identity  `json:"identity"`
	Name           string         `json:"name,omitempty"`
	Email          string         `json:"email,omitempty"`
	Issuer         string         `json:"issuer,omitempty"`
	Fingerprint    string         `json:"fingerprint,omitempty"`
	PostQuantum    string         `json:"postQuantum,omitempty"`
	PostQuantumKey sign.KeyMatch  `json:"postQuantumKey"`
	Claimed        *time.Time     `json:"claimedTime,omitempty"`
	Reason         string         `json:"reason,omitempty"`
}

func check(path string, s *store.Store) ([]byte, []*sign.Report, error) {
	data, err := load(path)
	if err != nil {
		return nil, nil, err
	}
	t, err := s.Trust()
	if err != nil {
		return nil, nil, err
	}
	f, err := pdf.Open(data)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", name(path), err)
	}
	if f.IsEncrypted() {
		return nil, nil, fmt.Errorf("%s is protected with a password, so its signatures can't be checked", name(path))
	}
	r, err := sign.Check(data, t)
	return data, r, err
}

func verify(c *context) error {
	c.saves()
	asJSON, version := c.Bool("json", false, ""), c.Int("save-signed", 0, "")
	files, err := c.read(1, -1)
	if err != nil {
		return err
	}
	if c.was("save-signed") && len(files) > 1 {
		return misuse("--save-signed is for one file")
	}
	if !c.was("save-signed") && (c.output != "" || c.folder != "") {
		return misuse("--output and --folder go with --save-signed")
	}
	s, err := store.Open()
	if err != nil {
		return err
	}
	type result struct {
		File       string    `json:"file"`
		Signatures []finding `json:"signatures"`
	}
	all := []result{}
	code := exit(0)
	for i, path := range files {
		data, reports, err := check(path, s)
		if err != nil {
			return err
		}
		if c.was("save-signed") {
			if *version < 1 || *version > len(reports) || reports[*version-1].SignedLength == 0 {
				return fmt.Errorf("there's no signature %d to go back to", *version)
			}
			r := reports[*version-1]
			if r.Integrity != sign.Intact {
				return fmt.Errorf("signature %d isn't valid, so what was signed can't be recovered", *version)
			}
			out, err := c.save(data[:r.SignedLength], path, " (as signed)")
			saved(out)
			return err
		}
		one := result{path, []finding{}}
		if len(reports) == 0 {
			code = max(code, attention)
		}
		for _, r := range reports {
			switch r.Verdict() {
			case sign.Bad:
				code = max(code, bad)
			case sign.Caution:
				code = max(code, attention)
			}
			one.Signatures = append(one.Signatures, describeReport(r))
		}
		all = append(all, one)
		if *asJSON {
			continue
		}
		if i > 0 {
			fmt.Println()
		}
		fmt.Println(clean(path))
		if len(reports) == 0 {
			fmt.Println("This PDF isn't digitally signed.")
		}
		for n, f := range one.Signatures {
			fmt.Printf("\n%d. %s: %s\n", n+1, map[sign.Verdict]string{sign.Good: "OK", sign.Caution: "CHECK", sign.Bad: "BAD"}[f.Verdict], f.Summary)
			for _, l := range f.Details {
				fmt.Println("   " + l)
			}
			if f.Fingerprint != "" && f.Verdict != sign.Bad {
				fmt.Println("   Certificate fingerprint:", sign.Grouped(f.Fingerprint))
			}
		}
	}
	if *asJSON {
		if err := printJSON(all); err != nil {
			return err
		}
	}
	if code != 0 {
		return code
	}
	return nil
}

func describeReport(r *sign.Report) finding {
	f := finding{Verdict: r.Verdict(), Integrity: r.Integrity, Later: r.Later, Identity: r.Identity, PostQuantum: r.PostQuantum,
		PostQuantumKey: r.PostQuantumKey, Reason: clean(r.Reason), Details: []string{}}
	who, issuer := "unknown", ""
	if c := r.Certificate; c != nil {
		who, issuer = clean(c.Name), clean(c.IssuerName)
		f.Name, f.Email, f.Issuer, f.Fingerprint = who, clean(c.Email), issuer, c.Fingerprint()
	}
	if !r.Claimed.IsZero() {
		f.Claimed = &r.Claimed
	}
	say := func(s string, a ...any) { f.Details = append(f.Details, fmt.Sprintf(s, a...)) }

	switch {
	case r.Integrity == sign.Altered:
		f.Summary = "The signed content was changed. Don't rely on this signature."
		return f
	case r.Integrity == sign.Forged:
		f.Summary = fmt.Sprintf("This signature is false. It was not made by the certificate for “%s”.", who)
		return f
	case r.Integrity == sign.Unsupported:
		f.Summary = "This signature couldn't be checked"
		say("%s", clean(r.Problem))
		return f
	case r.Integrity == sign.Outdated:
		f.Summary = "Signed as " + who + ", with outdated security"
	case r.PostQuantumBroken:
		f.Summary = "The post-quantum signature is false. Don't rely on this file."
	case r.Later == sign.Changes:
		f.Summary = "Changed after " + who + " signed"
	case r.PostQuantumKey == sign.Missing:
		f.Summary = "Signed as " + who + ", without the post-quantum part you'd expect"
	case r.PostQuantumKey == sign.Different:
		f.Summary = "Signed as " + who + ", with a different post-quantum key"
	case r.Identity == sign.You:
		f.Summary = "Signed by you, " + who
	case r.Identity == sign.Remembered:
		f.Summary = "Signed by " + clean(r.RememberedAs)
	case r.Identity == sign.Confirmed:
		f.Summary = "Signed by " + who
	default:
		f.Summary = "Signed as " + who + ", not confirmed"
	}

	if r.Integrity == sign.Outdated {
		say("It relies on SHA-1, which can be faked, so it proves very little.")
	} else {
		switch r.Later {
		case sign.Nothing:
			say("Nothing has changed since it was signed.")
		case sign.Signatures:
			say("Only more signatures have been added since.")
		case sign.Changes:
			say("Something other than a signature was added afterwards. That can be harmless, such as a filled-in form, but this signature doesn't cover it.")
		}
	}
	switch r.Identity {
	case sign.You:
		say("This is one of your certificates.")
	case sign.Remembered:
		say("You've remembered this certificate.")
	case sign.Confirmed:
		say("Identity confirmed by %s, which this computer trusts.", issuer)
	case sign.SelfMade:
		say("The signer made this certificate, so nobody has confirmed who they are.")
	case sign.Unconfirmed:
		say("The certificate was issued by %s, which this computer doesn't recognise.", issuer)
	case sign.NotValidThen:
		say("The certificate wasn't valid at the signing time.")
	}
	if r.PostQuantum != "" {
		if r.PostQuantumOnly {
			say("Signed with post-quantum security (%s).", r.PostQuantum)
		} else {
			say("Also signed with post-quantum security (%s), and that checks out too.", r.PostQuantum)
		}
	}
	switch r.PostQuantumKey {
	case sign.Missing:
		say("This signer's post-quantum key was recorded when you remembered them, but this file doesn't use it. They may have chosen a standard signature. If it matters, ask them.")
	case sign.Different:
		say("It isn't the post-quantum key recorded for this signer. They may have a new computer or a new key. Ask them before relying on it.")
	case sign.Matches:
		say("The post-quantum key matches the one on record.")
	case sign.NotRecorded:
		if r.Identity == sign.Remembered && r.PostQuantum != "" && !r.PostQuantumOnly {
			say("Its post-quantum key isn't on record yet. To record it, forget this signer and remember them again.")
		}
	}
	if !r.Claimed.IsZero() {
		say("Signed %s, according to the signer's computer.", r.Claimed.Local().Format("2 January 2006 at 15:04 MST"))
	}
	if r.Reason != "" {
		say("Reason: %s", clean(r.Reason))
	}
	return f
}

const signersHelp = `
list                     Show the signers you've remembered
remember FILE            Remember who signed this file
      --fingerprint TEXT   Their fingerprint, as they gave it to you. Needed
      --name NAME          What to call them. The certificate's name if left out
      --signature N        Which signature. The first if left out
forget NAME              Stop trusting one

Anyone can put any name on a certificate. Before remembering someone, ask them to read you their
fingerprint, by phone or face to face. Don't copy it from the file you're checking.
`

func signers(c *context) error {
	typed, called, n := c.String("fingerprint", "", ""), c.String("name", "", ""), c.Int("signature", 1, "")
	args, err := c.read(1, 2)
	if err != nil {
		return err
	}
	s, err := store.Open()
	if err != nil {
		return err
	}
	if args[0] == "list" {
		people, err := s.People()
		if err != nil {
			return err
		}
		for fingerprint, who := range people {
			fmt.Printf("%s\n  Fingerprint: %s\n", clean(who.Name), sign.Grouped(fingerprint))
		}
		if len(people) == 0 {
			note("You haven't remembered anyone yet.")
		}
		return nil
	}
	if args[0] != "remember" && args[0] != "forget" {
		return misuse("use list, remember or forget")
	}
	if len(args) < 2 {
		return misuse("the %s is missing", map[string]string{"remember": "file", "forget": "name"}[args[0]])
	}
	if args[0] == "forget" {
		gone, err := s.Forget(args[1])
		if err == nil {
			note("You no longer trust %s.", clean(gone))
		}
		return err
	}
	if *typed == "" {
		return misuse("ask the signer to read you their fingerprint, then add it with --fingerprint")
	}
	_, reports, err := check(args[1], s)
	if err != nil {
		return err
	}
	if len(reports) == 0 {
		return fmt.Errorf("%s isn't digitally signed", name(args[1]))
	}
	if *n < 1 || *n > len(reports) {
		return fmt.Errorf("there's no signature %d", *n)
	}
	r := reports[*n-1]
	if r.Integrity != sign.Intact || r.Verdict() == sign.Bad {
		return errors.New("this signature isn't valid, so its signer can't be remembered")
	}
	if !store.SameFingerprint(*typed, r.Certificate.Fingerprint()) {
		return errors.New("that isn't the fingerprint of the certificate in this file. It may be from someone else, or mistyped. Don't rely on this file until they match")
	}
	who := strings.TrimSpace(first(clean(*called), clean(r.Certificate.Name)))
	if err := s.Remember(r.Certificate, r.Companion, who); err != nil {
		return err
	}
	note("From now on, files signed with this certificate show as signed by %s.", who)
	return nil
}
