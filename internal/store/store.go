// Package store keeps certificates, remembered signers and handwritten signatures on this computer.
package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/srikary12/latchpdf-cli/internal/sign"
)

type Store struct{ dir string }

// Open uses LATCHPDF_HOME if it's set, otherwise the usual place for settings.
func Open() (*Store, error) {
	if dir := os.Getenv("LATCHPDF_HOME"); dir != "" {
		return &Store{dir}, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	return &Store{filepath.Join(dir, "latchpdf")}, nil
}

func (s *Store) Dir() string { return s.dir }

// write replaces a file in one step, readable only by its owner.
func (s *Store) write(name string, data []byte) error {
	path := filepath.Join(s.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".new-*") // made with 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// sealed is a private key, encrypted unless Salt is empty.
type sealed struct {
	Certificate []byte `json:"certificate"`
	Key         []byte `json:"key"`
	Salt        []byte `json:"salt,omitempty"`
	Nonce       []byte `json:"nonce,omitempty"`
}

func lockFor(password string, salt []byte) cipher.AEAD {
	block, _ := aes.NewCipher(argon2.IDKey([]byte(password), salt, 3, 64*1024, 4, 32))
	aead, _ := cipher.NewGCM(block)
	return aead
}

func seal(s *sign.Signer, password string) (sealed, error) {
	key, err := s.Key()
	out := sealed{Certificate: s.Certificate.Raw, Key: key}
	if err != nil || password == "" {
		return out, err
	}
	out.Salt, out.Nonce = make([]byte, 16), make([]byte, 12)
	rand.Read(out.Salt)
	rand.Read(out.Nonce)
	out.Key = lockFor(password, out.Salt).Seal(nil, out.Nonce, key, out.Certificate)
	return out, nil
}

func (s sealed) open(password string) (*sign.Signer, error) {
	key := s.Key
	if len(s.Salt) > 0 {
		aead := lockFor(password, s.Salt)
		if len(s.Nonce) != aead.NonceSize() {
			return nil, errors.New("this saved certificate is damaged")
		}
		var err error
		if key, err = aead.Open(nil, s.Nonce, key, s.Certificate); err != nil {
			return nil, sign.ErrWrongPassword
		}
	}
	return sign.OpenKey(s.Certificate, key)
}

// Identity is a certificate made here, with its post-quantum companion.
type Identity struct {
	Certificate, Companion *sign.Certificate
	HasPassword            bool
	main, extra            sealed
}

type identityFile struct {
	Main  *sealed `json:"main,omitempty"` // empty for the companion of a .p12 file
	Extra sealed  `json:"postQuantum"`
}

const identities = "certificates"

func (s *Store) load() (own []*Identity, companions map[string]string, err error) {
	companions = map[string]string{}
	files, err := os.ReadDir(filepath.Join(s.dir, identities))
	if errors.Is(err, os.ErrNotExist) {
		return nil, companions, nil
	}
	if err != nil {
		return nil, nil, err
	}
	for _, x := range files {
		fingerprint, ok := strings.CutSuffix(x.Name(), ".json")
		if !ok {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, identities, x.Name()))
		if err != nil {
			return nil, nil, err
		}
		var f identityFile
		if json.Unmarshal(data, &f) != nil {
			continue
		}
		extra := sign.ParseCertificate(f.Extra.Certificate)
		if extra != nil {
			companions[fingerprint] = extra.Fingerprint()
		}
		if f.Main == nil {
			continue
		}
		c := sign.ParseCertificate(f.Main.Certificate)
		if c == nil || extra == nil || c.Fingerprint() != fingerprint {
			continue
		}
		own = append(own, &Identity{c, extra, len(f.Main.Salt) > 0, *f.Main, f.Extra})
	}
	slices.SortFunc(own, func(a, b *Identity) int { return b.Certificate.NotBefore.Compare(a.Certificate.NotBefore) })
	return own, companions, nil
}

// Identities lists the certificates made here, newest first.
func (s *Store) Identities() ([]*Identity, error) {
	own, _, err := s.load()
	return own, err
}

// Find looks a certificate up by name, or by the start of its fingerprint.
func (s *Store) Find(name string) (*Identity, error) {
	own, err := s.Identities()
	if err != nil {
		return nil, err
	}
	var found []*Identity
	for _, i := range own {
		if name == "" || strings.EqualFold(i.Certificate.Name, name) || isStart(name, i.Certificate.Fingerprint()) {
			found = append(found, i)
		}
	}
	switch {
	case len(own) == 0:
		return nil, errors.New("you don't have a certificate yet. Create one with \"latchpdf certificates create\"")
	case len(found) == 0:
		return nil, fmt.Errorf("you don't have a certificate called %q. See \"latchpdf certificates list\"", name)
	case len(found) > 1 && name == "":
		return nil, errors.New("you have more than one certificate. Choose one with --certificate")
	case len(found) > 1:
		return nil, fmt.Errorf("more than one certificate matches %q. Use the start of its fingerprint instead", name)
	}
	return found[0], nil
}

func plain(fingerprint string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", ":", "").Replace(fingerprint))
}

func isStart(typed, fingerprint string) bool {
	typed = plain(typed)
	return len(typed) >= 6 && strings.HasPrefix(fingerprint, typed)
}

// Create makes a certificate, and a post-quantum one to go with it.
func (s *Store) Create(name, email, password string) (*Identity, error) {
	main, err := sign.NewStandard(name, email)
	if err != nil {
		return nil, err
	}
	extra, err := sign.NewPostQuantum(name, email)
	if err != nil {
		return nil, err
	}
	a, err1 := seal(main, password)
	b, err2 := seal(extra, password)
	data, err3 := json.Marshal(identityFile{&a, b})
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, err
	}
	if err := s.write(filepath.Join(identities, main.Certificate.Fingerprint()+".json"), data); err != nil {
		return nil, err
	}
	return &Identity{main.Certificate, extra.Certificate, password != "", a, b}, nil
}

func (i *Identity) Open(password string) (main, extra *sign.Signer, err error) {
	if i.Certificate.NotAfter.Before(time.Now()) {
		return nil, nil, errors.New("this certificate has expired. Create a new one with \"latchpdf certificates create\"")
	}
	if main, err = i.main.open(password); err == nil {
		extra, err = i.extra.open(password)
	}
	return
}

// Delete destroys the key. Files already signed stay valid.
func (s *Store) Delete(i *Identity) error {
	return os.Remove(filepath.Join(s.dir, identities, i.Certificate.Fingerprint()+".json"))
}

// Companion returns the post-quantum key that goes with a .p12 file, making it the first time. It's
// protected with the same password.
func (s *Store) Companion(main *sign.Signer, password string) (*sign.Signer, error) {
	name := filepath.Join(identities, main.Certificate.Fingerprint()+".json")
	if data, err := os.ReadFile(filepath.Join(s.dir, name)); err == nil {
		var f identityFile
		if err := json.Unmarshal(data, &f); err != nil {
			return nil, errors.New("this certificate's saved post-quantum key is damaged")
		}
		k, err := f.Extra.open(password)
		if err != nil {
			return nil, fmt.Errorf("this certificate's saved post-quantum key couldn't be opened: %w", err)
		}
		if k.Certificate.NotAfter.After(time.Now()) {
			return k, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	k, err := sign.NewPostQuantum(main.Certificate.Name, main.Certificate.Email)
	if err != nil {
		return nil, err
	}
	b, err := seal(k, password)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(identityFile{Extra: b})
	if err != nil {
		return nil, err
	}
	return k, s.write(name, data)
}

// Remembered signers

type Person struct {
	Name      string `json:"name"`
	Companion string `json:"postQuantum,omitempty"` // fingerprint
}

const people = "signers.json"

// People maps fingerprints to the signers the user has chosen to remember.
func (s *Store) People() (map[string]Person, error) {
	out := map[string]Person{}
	data, err := os.ReadFile(filepath.Join(s.dir, people))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(data, &out) != nil {
		return nil, fmt.Errorf("%s is damaged", filepath.Join(s.dir, people))
	}
	return out, nil
}

func (s *Store) setPeople(p map[string]Person) error {
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return s.write(people, data)
}

// Remember records the signer's post-quantum certificate too, so a later file without it stands out.
func (s *Store) Remember(c, companion *sign.Certificate, name string) error {
	p, err := s.People()
	if err != nil {
		return err
	}
	who := Person{Name: name}
	if companion != nil && companion.Fingerprint() != c.Fingerprint() {
		who.Companion = companion.Fingerprint()
	}
	p[c.Fingerprint()] = who
	return s.setPeople(p)
}

func (s *Store) Forget(name string) (string, error) {
	p, err := s.People()
	if err != nil {
		return "", err
	}
	var found []string
	for fingerprint, who := range p {
		if strings.EqualFold(who.Name, name) || isStart(name, fingerprint) {
			found = append(found, fingerprint)
		}
	}
	if len(found) == 0 {
		return "", fmt.Errorf("you haven't remembered anyone called %q. See \"latchpdf signers list\"", name)
	}
	if len(found) > 1 {
		return "", fmt.Errorf("more than one signer matches %q. Use the start of the fingerprint instead", name)
	}
	gone := p[found[0]].Name
	delete(p, found[0])
	return gone, s.setPeople(p)
}

// Trust is everyone the user knows, for checking signatures.
func (s *Store) Trust() (sign.Trust, error) {
	own, companions, err := s.load()
	if err != nil {
		return sign.Trust{}, err
	}
	t := sign.Trust{Known: map[string]string{}, Mine: map[string]bool{}, Companions: companions}
	for _, i := range own {
		t.Mine[i.Certificate.Fingerprint()] = true
	}
	p, err := s.People()
	if err != nil {
		return t, err
	}
	for fingerprint, who := range p {
		t.Known[fingerprint] = who.Name
		if who.Companion != "" {
			t.Companions[fingerprint] = who.Companion
		}
	}
	return t, nil
}

// SameFingerprint compares what someone typed with a whole fingerprint.
func SameFingerprint(typed, fingerprint string) bool { return plain(typed) == fingerprint }

// Handwritten signatures

const signatures = "signatures"

func signatureFile(name string) (string, error) {
	if name == "" || len(name) > 100 || strings.HasPrefix(name, ".") || strings.ContainsAny(name, "/\\\x00\n") {
		return "", fmt.Errorf("%q can't be used as a name", name)
	}
	return filepath.Join(signatures, name+".png"), nil
}

func (s *Store) Signatures() ([]string, error) {
	files, err := os.ReadDir(filepath.Join(s.dir, signatures))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var out []string
	for _, f := range files {
		if name, ok := strings.CutSuffix(f.Name(), ".png"); ok && !strings.HasPrefix(name, ".") {
			out = append(out, name)
		}
	}
	return out, err
}

func (s *Store) Signature(name string) ([]byte, error) {
	all, err := s.Signatures()
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, errors.New("you haven't saved a signature yet. Add one with \"latchpdf signatures add\"")
	}
	if name == "" {
		if len(all) > 1 {
			return nil, errors.New("you have more than one signature. Choose one with --signature")
		}
		name = all[0]
	}
	path, err := signatureFile(name)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(s.dir, path))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("you don't have a signature called %q. See \"latchpdf signatures list\"", name)
	}
	return data, err
}

func (s *Store) AddSignature(name string, png []byte, replace bool) error {
	path, err := signatureFile(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(s.dir, path)); err == nil && !replace {
		return fmt.Errorf("you already have a signature called %q. Use --force to replace it", name)
	}
	return s.write(path, png)
}

func (s *Store) DeleteSignature(name string) error {
	path, err := signatureFile(name)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(s.dir, path)); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("you don't have a signature called %q. See \"latchpdf signatures list\"", name)
	} else if err != nil {
		return err
	}
	return nil
}
