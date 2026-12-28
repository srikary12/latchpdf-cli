package sign

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/mldsa"
	"crypto/rsa"
	_ "crypto/sha1"
	"crypto/x509"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/srikary12/latchpdf-cli/internal/pdf"
)

type Integrity string

const (
	Intact      Integrity = "intact"
	Altered     Integrity = "altered"     // the signed bytes aren't what was signed
	Forged      Integrity = "forged"      // the signature itself doesn't match the certificate
	Outdated    Integrity = "outdated"    // relies on SHA-1, which can be faked
	Unsupported Integrity = "unsupported" // see Problem
)

type Later string

const (
	Nothing    Later = "nothing"
	Signatures Later = "signatures"
	Changes    Later = "changes"
)

type Identity string

const (
	You          Identity = "you"
	Remembered   Identity = "remembered"
	Confirmed    Identity = "confirmed"
	SelfMade     Identity = "self-made"
	Unconfirmed  Identity = "unconfirmed"
	NotValidThen Identity = "not-valid-then"
)

// KeyMatch says whether the post-quantum key is the one recorded for this signer.
type KeyMatch string

const (
	NotRecorded KeyMatch = "not-recorded"
	Matches     KeyMatch = "matches"
	Missing     KeyMatch = "missing"
	Different   KeyMatch = "different"
)

type Verdict string

const (
	Good    Verdict = "good"
	Caution Verdict = "caution"
	Bad     Verdict = "bad"
)

// Report is what was found out about one signature.
type Report struct {
	Field             string
	Integrity         Integrity
	Problem           string
	Later             Later
	Identity          Identity
	RememberedAs      string
	PostQuantum       string // the algorithm of a valid post-quantum signature
	PostQuantumBroken bool
	PostQuantumKey    KeyMatch
	PostQuantumOnly   bool
	Companion         *Certificate // behind a valid post-quantum signature
	Certificate       *Certificate
	Claimed           time.Time
	Reason            string
	SignedLength      int // how much of the file this signature vouches for
}

func (r *Report) Verdict() Verdict {
	switch r.Integrity {
	case Altered, Forged:
		return Bad
	case Outdated, Unsupported:
		return Caution
	}
	if r.PostQuantumBroken {
		return Bad
	}
	if r.Later == Changes || r.PostQuantumKey == Missing || r.PostQuantumKey == Different {
		return Caution
	}
	switch r.Identity {
	case You, Remembered, Confirmed:
		return Good
	}
	return Caution
}

// Trust is who the user knows.
type Trust struct {
	Known      map[string]string // fingerprints to names
	Mine       map[string]bool
	Companions map[string]string // fingerprints to those of the same person's post-quantum certificate
	Roots      *x509.CertPool    // nil for the ones this computer trusts
}

// Check examines every signature, oldest first.
func Check(data []byte, t Trust) ([]*Report, error) {
	f, err := pdf.Open(data)
	if err != nil {
		return nil, err
	}
	// Someone known by both certificates is also known when they sign with only the post-quantum one.
	known, mine := map[string]string{}, map[string]bool{}
	for k, v := range t.Known {
		known[k] = v
	}
	for k, v := range t.Mine {
		mine[k] = v
	}
	for main, extra := range t.Companions {
		if name, ok := known[main]; ok && known[extra] == "" {
			known[extra] = name
		}
		if mine[main] {
			mine[extra] = true
		}
	}
	t.Known, t.Mine = known, mine
	signed, _ := f.SignatureFields()
	var out []*Report
	for _, s := range signed {
		out = append(out, report(f, s, t))
	}
	slices.SortStableFunc(out, func(a, b *Report) int { return a.SignedLength - b.SignedLength })
	return out, nil
}

func report(f *pdf.File, s pdf.SignatureField, t Trust) *Report {
	r := &Report{Field: s.Name, Integrity: Altered, Later: Nothing, Identity: Unconfirmed, PostQuantumKey: NotRecorded}
	r.Claimed = date(pdf.Text(f.Resolve(s.Value["M"])))
	r.Reason = pdf.Text(f.Resolve(s.Value["Reason"]))
	if format := f.Name(s.Value["SubFilter"]); format != "ETSI.CAdES.detached" && format != "adbe.pkcs7.detached" {
		r.Integrity, r.Problem = Unsupported, "Uses an older signature format ("+first(string(format), "unknown")+")."
		if format == "ETSI.RFC3161" {
			r.Problem = "This is a timestamp, not a person's signature."
		}
		return r
	}
	// The only bytes left out may be the signature value itself. Anything looser would let someone hide
	// changes in the gap.
	b := f.Bytes
	var at []int
	for _, x := range f.Array(s.Value["ByteRange"]) {
		n, ok := f.Int(x)
		if !ok {
			return r
		}
		at = append(at, n)
	}
	contents, ok := f.Resolve(s.Value["Contents"]).(pdf.String)
	if !ok || len(at) != 4 || at[0] != 0 || at[1] <= 0 || at[2] <= at[1]+1 || at[3] < 0 || at[2] > len(b) || at[3] > len(b)-at[2] ||
		b[at[1]] != '<' || b[at[2]-1] != '>' {
		return r
	}
	l := pdf.Lexer{B: b[:at[2]], I: at[1]}
	if written, err := l.Object(); err != nil || l.I != at[2] || !pdf.Equal(written, contents) {
		return r
	}
	end := at[2] + at[3]
	r.SignedLength = end
	content := append(bytes.Clone(b[:at[1]]), b[at[2]:end]...)

	c := checkCMS(contents, content)
	r.Integrity, r.Problem, r.Certificate = c.integrity, c.problem, c.certificate
	if c.certificate == nil || c.integrity != Intact && c.integrity != Outdated {
		return r
	}
	if c.isPostQuantum {
		r.PostQuantumOnly, r.PostQuantum, r.Companion = true, c.kind(), c.certificate
	} else if c.inner != nil {
		if in := checkCMS(c.inner, content); in.integrity == Intact && in.isPostQuantum {
			r.PostQuantum, r.Companion = in.kind(), in.certificate
		} else {
			r.PostQuantumBroken = true
		}
	}
	r.Identity, r.RememberedAs = identify(c, r.Claimed, t)
	if expected := t.Companions[c.certificate.Fingerprint()]; expected != "" && !r.PostQuantumBroken {
		switch {
		case r.Companion == nil && r.Identity == You:
			// You know which kind you chose, so your own files aren't flagged.
		case r.Companion == nil:
			// Someone able to forge the standard signature would simply leave this part out.
			r.PostQuantumKey = Missing
		case r.Companion.Fingerprint() == expected:
			r.PostQuantumKey = Matches
		default:
			r.PostQuantumKey = Different
		}
	}
	if len(bytes.Trim(b[end:], "\t\n\r ")) > 0 {
		r.Later = Changes
		if old, err := pdf.Open(b[:end]); err == nil && pdf.OnlySignaturesAdded(old, f) {
			r.Later = Signatures
		}
	}
	return r
}

func date(s string) time.Time {
	s = strings.TrimPrefix(s, "D:")
	if len(s) < 14 {
		return time.Time{}
	}
	t, err := time.Parse("20060102150405", s[:14])
	if err != nil {
		return time.Time{}
	}
	if zone := strings.ReplaceAll(s[14:], "'", ""); len(zone) >= 3 && (zone[0] == '+' || zone[0] == '-') {
		if len(zone) < 5 {
			zone = zone[:3] + "00"
		}
		if z, err := time.Parse("20060102150405-0700", s[:14]+zone[:5]); err == nil {
			return z.UTC()
		}
	}
	return t
}

type result struct {
	integrity     Integrity
	problem       string
	certificate   *Certificate
	others        [][]byte
	isPostQuantum bool
	inner         []byte
}

func (r result) kind() string {
	if bytes.Equal(r.certificate.keyAlgorithm, oidMLDSA87) {
		return "ML-DSA-87"
	}
	return "ML-DSA-65"
}

func hashNamed(id *node) (crypto.Hash, bool) {
	for h, ids := range map[crypto.Hash][][]byte{
		crypto.SHA1: {oidSHA1, oidRSASHA1, oidECDSASHA1}, crypto.SHA256: {oidSHA256, oidRSASHA256, oidECDSASHA256},
		crypto.SHA384: {oidSHA384, oidRSASHA384, oidECDSASHA384}, crypto.SHA512: {oidSHA512, oidRSASHA512, oidECDSASHA512}} {
		if slices.ContainsFunc(ids, id.is) {
			return h, true
		}
	}
	return 0, false
}

func sum(h crypto.Hash, b []byte) []byte {
	w := h.New()
	w.Write(b)
	return w.Sum(nil)
}

// checkCMS checks a detached signature with a single signer.
func checkCMS(data, content []byte) result {
	unreadable := result{integrity: Unsupported, problem: "The signature data couldn't be read."}
	top := parse(data)
	if len(top.children()) != 2 || !top.child(0).is(oidSignedData) {
		return unreadable
	}
	body := top.child(1).child(0).children()
	// The content must not be carried inside, or a reader could check that instead of the PDF.
	if len(body) < 4 || len(body[2].children()) != 1 {
		return unreadable
	}
	infos := body[len(body)-1]
	if infos.tag != 0x31 || len(infos.children()) != 1 {
		return unreadable
	}
	var certs [][]byte
	for _, x := range body {
		if x.tag == 0xA0 {
			for _, c := range x.children() {
				if c.tag == 0x30 {
					certs = append(certs, c.full)
				}
			}
			break
		}
	}
	s := infos.child(0).children()
	if len(s) < 5 {
		return unreadable
	}
	var cert *Certificate
	if s[1].tag == 0x30 && len(s[1].children()) == 2 {
		for _, raw := range certs {
			if c := ParseCertificate(raw); c != nil && s[1].child(0).is(c.issuer) && s[1].child(1).is(c.serial) {
				cert = c
				break
			}
		}
	} else if len(certs) == 1 {
		cert = ParseCertificate(certs[0])
	}
	if cert == nil {
		return result{integrity: Unsupported, problem: "The signer's certificate is missing."}
	}
	i := 3
	var attributes *node
	if s[3].tag == 0xA0 {
		attributes = s[3]
		i++
	}
	hash, ok := hashNamed(s[2].child(0))
	if len(s) < i+2 || !ok {
		return result{integrity: Unsupported, problem: "Uses an unknown hash.", certificate: cert}
	}
	algorithm, signature := s[i], s[i+1].octets()
	r := result{integrity: Intact, certificate: cert}
	r.isPostQuantum = bytes.Equal(cert.keyAlgorithm, oidMLDSA65) || bytes.Equal(cert.keyAlgorithm, oidMLDSA87)
	for _, c := range certs {
		if !bytes.Equal(c, cert.Raw) {
			r.others = append(r.others, c)
		}
	}
	message := content
	if attributes != nil {
		has := func(id []byte) bool {
			return slices.ContainsFunc(attributes.children(), func(n *node) bool { return n.child(0).is(id) })
		}
		// nil unless the attribute appears exactly once with one value.
		value := func(id []byte) *node {
			var found *node
			for _, a := range attributes.children() {
				if a.child(0).is(id) {
					if found != nil || len(a.children()) != 2 || len(a.child(1).children()) != 1 {
						return nil
					}
					found = a
				}
			}
			return found.child(1).child(0)
		}
		digest := value(oidDigest)
		if !value(oidContentType).is(oidData) || digest == nil {
			return unreadable
		}
		if !bytes.Equal(digest.octets(), sum(hash, content)) {
			r.integrity = Altered
		}
		if has(oidCertV2) {
			id := value(oidCertV2).child(0).child(0).children()
			if len(id) == 0 {
				return unreadable
			}
			// The hash is SHA-256 when it isn't named.
			named := crypto.SHA256
			if id[0].tag == 0x30 {
				if named, ok = hashNamed(id[0].child(0)); !ok {
					named = 0
				}
			}
			at := slices.IndexFunc(id, func(n *node) bool { return n.tag == 4 })
			if at < 0 || named == 0 || !bytes.Equal(id[at].octets(), sum(named, cert.Raw)) {
				r.integrity = Forged
				return r
			}
		}
		if has(oidPostQuantum) {
			inner := value(oidPostQuantum)
			if inner == nil {
				return unreadable
			}
			r.inner = inner.full
		}
		// What was signed is the attributes written as a plain SET.
		message = tlv(0x31, attributes.body)
	}
	valid, ok := verify(signature, algorithm, hash, message, cert)
	if !ok {
		r.integrity, r.problem = Unsupported, "Uses a signature type this tool can't check."
		return r
	}
	if !valid {
		r.integrity = Forged
		return r
	}
	if r.integrity == Intact && hash == crypto.SHA1 {
		r.integrity = Outdated
	}
	return r
}

// verify returns ok = false when there's no way to check this kind of signature.
func verify(signature []byte, algorithm *node, hash crypto.Hash, message []byte, cert *Certificate) (valid, ok bool) {
	id := algorithm.child(0)
	if id == nil {
		return false, false
	}
	if id.is(oidMLDSA65) || id.is(oidMLDSA87) {
		if !id.is(cert.keyAlgorithm) {
			return false, true
		}
		kind := mldsa.MLDSA65()
		if id.is(oidMLDSA87) {
			kind = mldsa.MLDSA87()
		}
		key, err := mldsa.NewPublicKey(kind, cert.keyBytes)
		return err == nil && mldsa.Verify(key, message, signature, nil) == nil, true
	}
	key, err := x509.ParsePKIXPublicKey(cert.keyInfo)
	if err != nil {
		return false, false
	}
	named, isNamed := hashNamed(id)
	if isNamed {
		hash = named
	}
	switch k := key.(type) {
	case *rsa.PublicKey:
		if id.is(oidPSS) {
			for _, x := range algorithm.child(1).children() {
				if h, ok := hashNamed(x.child(0).child(0)); ok && x.tag == 0xA0 && h != crypto.SHA1 {
					return rsa.VerifyPSS(k, h, sum(h, message), signature, nil) == nil, true
				}
			}
			return false, false
		}
		if !id.is(oidRSA) && !(isNamed && slices.ContainsFunc([][]byte{oidRSASHA1, oidRSASHA256, oidRSASHA384, oidRSASHA512}, id.is)) || k.N.BitLen() < 1024 {
			return false, false
		}
		return rsa.VerifyPKCS1v15(k, hash, sum(hash, message), signature) == nil, true
	case *ecdsa.PublicKey:
		if !id.is(oidEC) && !isNamed {
			return false, false
		}
		return ecdsa.VerifyASN1(k, sum(hash, message), signature), true
	}
	return false, false
}

func identify(c result, at time.Time, t Trust) (Identity, string) {
	cert := c.certificate
	if at.IsZero() {
		at = time.Now()
	}
	if at.Before(cert.NotBefore) || at.After(cert.NotAfter) {
		return NotValidThen, ""
	}
	if t.Mine[cert.Fingerprint()] {
		return You, ""
	}
	if name, ok := t.Known[cert.Fingerprint()]; ok {
		return Remembered, name
	}
	if cert.SelfIssued() {
		return SelfMade, ""
	}
	leaf, err := x509.ParseCertificate(cert.Raw)
	if err != nil {
		return Unconfirmed, ""
	}
	between := x509.NewCertPool()
	for _, raw := range c.others {
		if x, err := x509.ParseCertificate(raw); err == nil {
			between.AddCert(x)
		}
	}
	roots := t.Roots
	if roots == nil {
		roots = systemRoots()
	}
	// What a certificate is for is often marked in ways made for signing, which the standard check doesn't know.
	leaf.UnhandledCriticalExtensions = nil
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: between, CurrentTime: at, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
		return Unconfirmed, ""
	}
	return Confirmed, ""
}

// systemRoots lists the authorities that come with this computer. Apple's own checker may go online, so
// on a Mac the list is read instead.
var systemRoots = sync.OnceValue(func() *x509.CertPool {
	pool := x509.NewCertPool()
	if runtime.GOOS == "darwin" {
		list, err := exec.Command("/usr/bin/security", "find-certificate", "-a", "-p", "/System/Library/Keychains/SystemRootCertificates.keychain").Output()
		if err == nil {
			pool.AppendCertsFromPEM(list)
		}
		return pool
	}
	if system, err := x509.SystemCertPool(); err == nil {
		return system
	}
	return pool
})
