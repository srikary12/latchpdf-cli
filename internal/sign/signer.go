package sign

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"software.sslmate.com/src/go-pkcs12"

	"github.com/srikary12/latchpdf-cli/internal/pdf"
)

var (
	ErrLocked        = errors.New("the author certified this PDF and allows no changes, not even signatures")
	ErrWrongPassword = errors.New("that password doesn't open this certificate")
)

// Signer is a certificate and its private key.
type Signer struct {
	Certificate *Certificate
	Chain       [][]byte // issuers, excluding the certificate itself
	key         crypto.Signer
}

func (s *Signer) isPostQuantum() bool { _, ok := s.key.(*mldsa.PrivateKey); return ok }

func (s *Signer) sign(message []byte) ([]byte, error) {
	switch s.key.(type) {
	case *mldsa.PrivateKey:
		return s.key.Sign(rand.Reader, message, &mldsa.Options{})
	case *rsa.PrivateKey, *ecdsa.PrivateKey:
		sum := sha256.Sum256(message)
		return s.key.Sign(rand.Reader, sum[:], crypto.SHA256)
	}
	return nil, errors.New("this certificate's key type can't be used for signing PDFs")
}

func (s *Signer) algorithm() []byte {
	switch s.key.(type) {
	case *mldsa.PrivateKey:
		return seq(oidMLDSA65) // parameters must be absent (RFC 9882)
	case *rsa.PrivateKey:
		return seq(oidRSASHA256, []byte{5, 0})
	}
	return seq(oidECDSASHA256)
}

func (s *Signer) digest(b []byte) (algorithm, sum []byte) {
	if s.isPostQuantum() {
		h := sha512.Sum512(b)
		return seq(oidSHA512), h[:]
	}
	h := sha256.Sum256(b)
	return seq(oidSHA256), h[:]
}

func newSigner(name, email string, key crypto.Signer) (*Signer, error) {
	s := &Signer{key: key}
	var info []byte
	if k, ok := key.(*mldsa.PrivateKey); ok {
		info = seq(seq(oidMLDSA65), bits(k.PublicKey().Bytes()))
	} else {
		var err error
		if info, err = x509.MarshalPKIXPublicKey(key.Public()); err != nil {
			return nil, err
		}
	}
	raw, err := selfSigned(name, email, info, s.algorithm(), time.Now(), s.sign)
	if err != nil {
		return nil, err
	}
	if s.Certificate = ParseCertificate(raw); s.Certificate == nil {
		return nil, errors.New("the certificate couldn't be created")
	}
	return s, nil
}

// NewStandard makes a certificate with an ECDSA P-256 key.
func NewStandard(name, email string) (*Signer, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return newSigner(name, email, key)
}

// NewPostQuantum makes a certificate with an ML-DSA-65 key.
func NewPostQuantum(name, email string) (*Signer, error) {
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		return nil, err
	}
	return newSigner(name, email, key)
}

// OpenP12 reads a .p12 or .pfx file.
func OpenP12(data []byte, password string) (*Signer, error) {
	key, cert, chain, err := pkcs12.DecodeChain(data, password)
	if errors.Is(err, pkcs12.ErrIncorrectPassword) {
		return nil, ErrWrongPassword
	}
	if err != nil {
		return nil, errors.New("there's no usable certificate and key in this file")
	}
	k, ok := key.(crypto.Signer)
	c := ParseCertificate(cert.Raw)
	if !ok || c == nil {
		return nil, errors.New("this certificate's key type can't be used for signing PDFs")
	}
	switch k := k.(type) {
	case *ecdsa.PrivateKey:
	case *rsa.PrivateKey:
		if k.N.BitLen() < 2048 {
			return nil, errors.New("this certificate's key is too short to be safe")
		}
	default:
		return nil, errors.New("this certificate's key type can't be used for signing PDFs")
	}
	if c.NotAfter.Before(time.Now()) {
		return nil, errors.New("this certificate has expired")
	}
	s := &Signer{Certificate: c, key: k}
	for _, x := range chain {
		s.Chain = append(s.Chain, x.Raw)
	}
	return s, nil
}

// cms makes a detached signature with one signer.
func (s *Signer) cms(content []byte, signed ...[]byte) ([]byte, error) {
	digestAlgorithm, digest := s.digest(content)
	cert := sha256.Sum256(s.Certificate.Raw)
	attribute := func(id, value []byte) []byte { return seq(id, set(0x31, value)) }
	attributes := append([][]byte{
		attribute(oidContentType, oidData),
		attribute(oidDigest, octets(digest)),
		// Ties the signature to this exact certificate (PAdES requires it).
		attribute(oidCertV2, seq(seq(seq(octets(cert[:]))))),
	}, signed...)
	if s.isPostQuantum() {
		// Recommended by RFC 9882: signs the algorithm names as well.
		attributes = append(attributes, attribute(oidProtection, seq(digestAlgorithm, tlv(0xA1, parse(s.algorithm()).body))))
	}
	signature, err := s.sign(set(0x31, attributes...))
	if err != nil {
		return nil, err
	}
	info := seq(integer(1), seq(s.Certificate.issuer, s.Certificate.serial), digestAlgorithm, set(0xA0, attributes...), s.algorithm(), octets(signature))
	return seq(oidSignedData, tlv(0xA0, seq(integer(1), set(0x31, digestAlgorithm), seq(oidData),
		set(0xA0, append([][]byte{s.Certificate.Raw}, s.Chain...)...), set(0x31, info)))), nil
}

// Sign adds a signature to the end of a PDF, so existing content and earlier signatures aren't disturbed.
// extra, if given, adds a post-quantum signature inside the main one.
func Sign(data []byte, s, extra *Signer, reason string) ([]byte, error) {
	f, err := pdf.Open(data)
	if err != nil {
		return nil, err
	}
	if f.IsEncrypted() {
		return nil, pdf.ErrEncrypted
	}
	if f.IsLockedByAuthor() {
		return nil, ErrLocked
	}
	pages, err := f.Pages()
	root, ok := f.Trailer["Root"].(pdf.Ref)
	if err != nil || !ok || pages[0].Ref.Num == 0 {
		return nil, pdf.ErrDamaged
	}
	page := pages[0]
	_, names := f.SignatureFields()
	name := ""
	for i := 1; name == "" || names[name]; i++ {
		name = fmt.Sprintf("Signature%d", i)
	}
	sig := pdf.Ref{Num: f.NextNumber()}
	field := pdf.Ref{Num: sig.Num + 1}
	var objects []pdf.Update
	add := func(r pdf.Ref, o pdf.Object) {
		objects = append(objects, pdf.Update{Ref: r, Body: []byte(pdf.Write(o))})
	}

	own := page.Own.Clone()
	own["Annots"] = append(append(pdf.Array{}, f.Array(own["Annots"])...), field)
	add(page.Ref, own)
	add(field, pdf.Dict{"Type": pdf.Name("Annot"), "Subtype": pdf.Name("Widget"), "FT": pdf.Name("Sig"), "T": pdf.NewText(name),
		"V": sig, "P": page.Ref, "F": 132, "Rect": pdf.Array{0, 0, 0, 0}})
	form := f.Dict(f.Catalog()["AcroForm"]).Clone()
	form["Fields"] = append(append(pdf.Array{}, f.Array(form["Fields"])...), field)
	flags, _ := f.Int(form["SigFlags"])
	form["SigFlags"] = flags | 3
	if r, ok := f.Catalog()["AcroForm"].(pdf.Ref); ok && f.Dict(r) != nil {
		add(r, form)
	} else {
		catalog := f.Catalog().Clone()
		catalog["AcroForm"] = form
		add(root, catalog)
	}

	room := 6000 + len(s.Certificate.Raw)
	for _, c := range s.Chain {
		room += len(c)
	}
	if extra != nil {
		room += len(extra.Certificate.Raw) + 5000
	}
	body := "<</Type/Sig/Filter/Adobe.PPKLite/SubFilter/ETSI.CAdES.detached/ByteRange "
	rangeAt := len(body)
	body += "[" + strings.Repeat(" ", 40) + "]/Contents "
	contentsAt := len(body)
	body += "<" + strings.Repeat("0", room*2) + ">/M(" + time.Now().UTC().Format("D:20060102150405Z") + ")/Name" + pdf.Write(pdf.NewText(s.Certificate.Name))
	if reason != "" {
		body += "/Reason" + pdf.Write(pdf.NewText(reason))
	}
	objects = append(objects, pdf.Update{Ref: sig, Body: []byte(body + ">>")})

	out, offsets := f.Append(objects)
	start := offsets[sig.Num] + len(fmt.Sprintf("%d 0 obj\n", sig.Num))
	a := start + contentsAt
	b := a + room*2 + 2
	copy(out[start+rangeAt+1:], fmt.Sprintf("0 %d %d %d", a, b, len(out)-b))
	content := append(bytes.Clone(out[:a]), out[b:]...)
	// The standard signature covers the post-quantum one, so it can't be removed or swapped unnoticed. It has
	// to be a signed attribute: Apple's software rejects files with unknown unsigned ones.
	var signed [][]byte
	if extra != nil {
		inner, err := extra.cms(content)
		if err != nil {
			return nil, err
		}
		signed = append(signed, seq(oidPostQuantum, set(0x31, inner)))
	}
	signature, err := s.cms(content, signed...)
	if err != nil {
		return nil, err
	}
	if len(signature) > room {
		return nil, errors.New("the signature is too large. The certificate may have an unusually long chain")
	}
	hex.Encode(out[a+1:], signature)

	// Never hand back a file whose new signature doesn't check out.
	reports, err := Check(out, Trust{})
	if err != nil || len(reports) == 0 {
		return nil, errors.New("the finished signature didn't pass its own check")
	}
	mine := reports[len(reports)-1]
	if mine.Field != name || mine.Integrity != Intact || mine.Later != Nothing || extra != nil && mine.PostQuantum == "" {
		return nil, errors.New("the finished signature didn't pass its own check")
	}
	return out, nil
}

// Key is the private key in a form that OpenKey reads. Keep it secret.
func (s *Signer) Key() ([]byte, error) {
	if k, ok := s.key.(*mldsa.PrivateKey); ok {
		return k.Bytes(), nil
	}
	return x509.MarshalPKCS8PrivateKey(s.key)
}

// OpenKey puts a certificate back together with its key.
func OpenKey(certificate, key []byte) (*Signer, error) {
	broken := errors.New("this saved certificate is damaged")
	c := ParseCertificate(certificate)
	if c == nil {
		return nil, broken
	}
	if bytes.Equal(c.keyAlgorithm, oidMLDSA65) {
		k, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), key)
		if err != nil {
			return nil, broken
		}
		return &Signer{Certificate: c, key: k}, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(key)
	s, ok := k.(crypto.Signer)
	if err != nil || !ok {
		return nil, broken
	}
	return &Signer{Certificate: c, key: s}, nil
}
