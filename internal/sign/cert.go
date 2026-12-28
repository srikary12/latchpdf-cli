package sign

import (
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"
)

var (
	oidData         = oid("1.2.840.113549.1.7.1")
	oidSignedData   = oid("1.2.840.113549.1.7.2")
	oidContentType  = oid("1.2.840.113549.1.9.3")
	oidDigest       = oid("1.2.840.113549.1.9.4")
	oidCertV2       = oid("1.2.840.113549.1.9.16.2.47")
	oidProtection   = oid("1.2.840.113549.1.9.52")
	oidSHA1         = oid("1.3.14.3.2.26")
	oidSHA256       = oid("2.16.840.1.101.3.4.2.1")
	oidSHA384       = oid("2.16.840.1.101.3.4.2.2")
	oidSHA512       = oid("2.16.840.1.101.3.4.2.3")
	oidRSA          = oid("1.2.840.113549.1.1.1")
	oidPSS          = oid("1.2.840.113549.1.1.10")
	oidRSASHA1      = oid("1.2.840.113549.1.1.5")
	oidRSASHA256    = oid("1.2.840.113549.1.1.11")
	oidRSASHA384    = oid("1.2.840.113549.1.1.12")
	oidRSASHA512    = oid("1.2.840.113549.1.1.13")
	oidEC           = oid("1.2.840.10045.2.1")
	oidECDSASHA1    = oid("1.2.840.10045.4.1")
	oidECDSASHA256  = oid("1.2.840.10045.4.3.2")
	oidECDSASHA384  = oid("1.2.840.10045.4.3.3")
	oidECDSASHA512  = oid("1.2.840.10045.4.3.4")
	oidMLDSA65      = oid("2.16.840.1.101.3.4.3.18")
	oidMLDSA87      = oid("2.16.840.1.101.3.4.3.19")
	oidCommonName   = oid("2.5.4.3")
	oidOrganization = oid("2.5.4.10")
	oidEmail        = oid("1.2.840.113549.1.9.1")
	oidAltName      = oid("2.5.29.17")

	// LatchPDF's own signed attribute: a complete detached ML-DSA signature over the same bytes.
	oidPostQuantum = oid("2.25.186825152113272424008361669828192883999")
)

// Certificate is the parts of an X.509 certificate that are shown or needed.
type Certificate struct {
	Raw                             []byte
	issuer, subject, serial         []byte
	Name, Organization, Email       string
	IssuerName                      string
	NotBefore, NotAfter             time.Time
	keyAlgorithm, keyInfo, keyBytes []byte
}

func (c *Certificate) SelfIssued() bool { return string(c.issuer) == string(c.subject) }

// Fingerprint is the SHA-256 of the whole certificate.
func (c *Certificate) Fingerprint() string { return fmt.Sprintf("%X", sha256.Sum256(c.Raw)) }

// Grouped makes a fingerprint easier to read out.
func Grouped(fingerprint string) string {
	var b strings.Builder
	for i, r := range fingerprint {
		if i > 0 && i%4 == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func find(name *node, id []byte) string {
	for _, set := range name.children() {
		for _, pair := range set.children() {
			if pair.child(0).is(id) {
				return pair.child(1).text()
			}
		}
	}
	return ""
}

func first(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

// ParseCertificate returns nil if it can't be read.
func ParseCertificate(raw []byte) *Certificate {
	top := parse(raw)
	if len(top.children()) != 3 {
		return nil
	}
	f := top.child(0).children()
	if len(f) > 0 && f[0].tag == 0xA0 {
		f = f[1:]
	}
	if len(f) < 6 {
		return nil
	}
	from, ok1 := f[3].child(0).time()
	to, ok2 := f[3].child(1).time()
	alg := f[5].child(0).child(0)
	if !ok1 || !ok2 || alg == nil || f[5].child(1) == nil {
		return nil
	}
	c := &Certificate{Raw: top.full, serial: f[0].full, issuer: f[2].full, subject: f[4].full, NotBefore: from, NotAfter: to,
		keyAlgorithm: alg.full, keyInfo: f[5].full, keyBytes: f[5].child(1).bits(),
		Organization: find(f[4], oidOrganization), Email: find(f[4], oidEmail)}
	for _, x := range f[6:] {
		if x.tag != 0xA3 {
			continue
		}
		for _, ext := range x.child(0).children() {
			if !ext.child(0).is(oidAltName) {
				continue
			}
			value := ext.children()[len(ext.children())-1].octets()
			for _, n := range parse(value).children() {
				if n.tag == 0x81 {
					c.Email = string(n.body)
					break
				}
			}
		}
	}
	c.Name = first(find(f[4], oidCommonName), c.Organization, c.Email, "Unnamed certificate")
	c.IssuerName = first(find(f[2], oidCommonName), find(f[2], oidOrganization), "an unnamed issuer")
	return c
}

// selfSigned creates a certificate vouched for only by its own key.
func selfSigned(name, email string, keyInfo, algorithm []byte, now time.Time, sign func([]byte) ([]byte, error)) ([]byte, error) {
	serial := make([]byte, 16)
	rand.Read(serial)
	serial[0] = serial[0]&0x7f | 0x40
	subject := seq(set(0x31, seq(oidCommonName, tlv(12, []byte(name)))))
	yes := []byte{1, 1, 255}
	keyID := sha1.Sum(keyInfo) // an identifier, not security
	extensions := [][]byte{
		seq(oid("2.5.29.19"), yes, octets(seq())),                   // not an issuer
		seq(oid("2.5.29.15"), yes, octets(tlv(3, []byte{6, 0xC0}))), // signatures, non-repudiation
		seq(oid("2.5.29.14"), octets(octets(keyID[:]))),
	}
	if email != "" {
		extensions = append(extensions, seq(oidAltName, octets(seq(tlv(0x81, []byte(email))))))
	}
	body := seq(tlv(0xA0, integer(2)), tlv(2, serial), algorithm, subject,
		seq(derTime(now.Add(-5*time.Minute)), derTime(now.AddDate(5, 0, 0))), subject, keyInfo, tlv(0xA3, seq(extensions...)))
	signature, err := sign(body)
	if err != nil {
		return nil, err
	}
	return seq(body, algorithm, bits(signature)), nil
}
