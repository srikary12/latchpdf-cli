package pdf

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"errors"
)

// lock protects a new PDF with a password, using AES-256 as described in PDF 2.0.
type lock struct {
	key  []byte
	dict Dict
}

var ErrPasswordCharacters = errors.New("use only plain English letters, numbers and symbols in the password, up to 127 of them. PDF apps don't agree on how to read others")

func newLock(password string) (*lock, error) {
	if len(password) == 0 || len(password) > 127 {
		return nil, ErrPasswordCharacters
	}
	for _, c := range password {
		if c < 32 || c > 126 {
			return nil, ErrPasswordCharacters
		}
	}
	l, pw := &lock{key: random(32)}, []byte(password)
	// The same password opens the file and allows changes.
	make := func(extra []byte) (check, wrapped String) {
		salts := random(16)
		sum := passwordHash(pw, salts[:8], extra)
		return append(append(String{}, sum...), salts...), cbc(passwordHash(pw, salts[8:], extra), nil, l.key)
	}
	u, ue := make(nil)
	o, oe := make(u)
	perms := binary.LittleEndian.AppendUint32(nil, 0xFFFFFFFC)
	perms = append(append(perms, 255, 255, 255, 255, 'T', 'a', 'd', 'b'), random(4)...)
	block, _ := aes.NewCipher(l.key)
	block.Encrypt(perms, perms)
	l.dict = Dict{"Filter": Name("Standard"), "V": 5, "R": 6, "Length": 256, "P": -4, "U": u, "UE": ue, "O": o, "OE": oe, "Perms": String(perms),
		"StmF": Name("StdCF"), "StrF": Name("StdCF"),
		"CF": Dict{"StdCF": Dict{"CFM": Name("AESV3"), "AuthEvent": Name("DocOpen"), "Length": 32}}}
	return l, nil
}

func cbc(key, iv, data []byte) []byte {
	block, _ := aes.NewCipher(key)
	if iv == nil {
		iv = make([]byte, 16)
	}
	out := make([]byte, len(data))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, data)
	return out
}

func (l *lock) encrypt(data []byte) []byte {
	pad := 16 - len(data)%16
	padded := append(make([]byte, 0, len(data)+pad), data...)
	for range pad {
		padded = append(padded, byte(pad))
	}
	iv := random(16)
	return append(iv, cbc(l.key, iv, padded)...)
}

// hide encrypts the text inside an object.
func (l *lock) hide(o Object) Object {
	switch v := o.(type) {
	case String:
		return String(l.encrypt(v))
	case Array:
		out := make(Array, len(v))
		for i, x := range v {
			out[i] = l.hide(x)
		}
		return out
	case Dict:
		out := make(Dict, len(v))
		for k, x := range v {
			out[k] = l.hide(x)
		}
		return out
	}
	return o
}

// passwordHash is algorithm 2.B of ISO 32000-2, which is slow on purpose.
func passwordHash(password, salt, extra []byte) []byte {
	join := func(parts ...[]byte) []byte {
		var out []byte
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	first := sha256.Sum256(join(password, salt, extra))
	k := first[:]
	for i := 0; ; i++ {
		one := join(password, k, extra)
		var all []byte
		for range 64 {
			all = append(all, one...)
		}
		e := cbc(k[:16], k[16:32], all)
		sum := 0
		for _, b := range e[:16] {
			sum += int(b)
		}
		switch sum % 3 {
		case 0:
			h := sha256.Sum256(e)
			k = h[:]
		case 1:
			h := sha512.Sum384(e)
			k = h[:]
		default:
			h := sha512.Sum512(e)
			k = h[:]
		}
		if i >= 63 && int(e[len(e)-1]) <= i-31 {
			return k[:32]
		}
	}
}
