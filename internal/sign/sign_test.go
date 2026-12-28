package sign

import (
	"crypto/x509"
	"os"
	"testing"
	"time"
)

func read(t *testing.T, name string) []byte {
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Signatures made by OpenSSL, in kinds this tool reads but doesn't write.
func TestOpenSSL(t *testing.T) {
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(read(t, "ca.pem"))
	for name, want := range map[string]Integrity{"pss.der": Intact, "p384.der": Intact, "sha1.der": Outdated} {
		r := checkCMS(read(t, name), []byte("hello"))
		if r.integrity != want {
			t.Errorf("%s: %s %s", name, r.integrity, r.problem)
			continue
		}
		if c := checkCMS(read(t, name), []byte("jello")); c.integrity != Altered {
			t.Errorf("%s: changed content is %s", name, c.integrity)
		}
		when := r.certificate.NotBefore.Add(time.Hour)
		if who, _ := identify(r, when, Trust{Roots: roots}); who != Confirmed {
			t.Errorf("%s: with its authority trusted, the signer is %s", name, who)
		}
		if who, _ := identify(r, when, Trust{}); who != Unconfirmed {
			t.Errorf("%s: with an unknown authority, the signer is %s", name, who)
		}
		if who, _ := identify(r, r.certificate.NotAfter.Add(time.Hour), Trust{Roots: roots}); who != NotValidThen {
			t.Errorf("%s: after it ran out, the signer is %s", name, who)
		}
		// Any change to the signature itself has to be noticed.
		bad := read(t, name)
		bad[len(bad)-5] ^= 1
		if c := checkCMS(bad, []byte("hello")); c.integrity == Intact || c.integrity == Outdated {
			t.Errorf("%s: a changed signature is %s", name, c.integrity)
		}
	}
}

func TestSystemRoots(t *testing.T) {
	if systemRoots().Equal(x509.NewCertPool()) {
		t.Error("this computer's trusted authorities couldn't be read")
	}
}

func TestDates(t *testing.T) {
	for s, want := range map[string]string{"D:20260102030405Z": "2026-01-02T03:04:05Z", "D:20260102030405+05'30'": "2026-01-01T21:34:05Z",
		"D:20260102030405-08": "2026-01-02T11:04:05Z", "D:20260102030405": "2026-01-02T03:04:05Z", "nonsense": "0001-01-01T00:00:00Z"} {
		if got := date(s).Format(time.RFC3339); got != want {
			t.Errorf("%s: %s, not %s", s, got, want)
		}
	}
}
