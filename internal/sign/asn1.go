// Package sign signs PDFs digitally and checks the signatures in them. The format is described in
// https://github.com/srikary12/latchpdf/blob/main/docs/SIGNATURES.md.
package sign

import (
	"bytes"
	"encoding/asn1"
	"math/big"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
)

// Writing

func tlv(tag byte, parts ...[]byte) []byte {
	body := bytes.Join(parts, nil)
	out := []byte{tag}
	if n := len(body); n < 128 {
		out = append(out, byte(n))
	} else {
		size := big.NewInt(int64(n)).Bytes()
		out = append(append(out, 0x80|byte(len(size))), size...)
	}
	return append(out, body...)
}

func seq(parts ...[]byte) []byte { return tlv(0x30, parts...) }
func octets(b []byte) []byte     { return tlv(4, b) }
func bits(b []byte) []byte       { return tlv(3, []byte{0}, b) }
func integer(n byte) []byte      { return []byte{2, 1, n} } // 0 to 127 is all that's needed

// set sorts its members, as DER requires.
func set(tag byte, parts ...[]byte) []byte {
	parts = slices.Clone(parts)
	slices.SortFunc(parts, bytes.Compare)
	return tlv(tag, parts...)
}

func derTime(t time.Time) []byte {
	t = t.UTC()
	if t.Year() < 2050 {
		return tlv(23, []byte(t.Format("060102150405Z")))
	}
	return tlv(24, []byte(t.Format("20060102150405Z")))
}

// oid accepts numbers of any size, because UUID-based identifiers (2.25.x) are 128 bits long.
func oid(dotted string) []byte {
	var arcs []*big.Int
	for _, s := range strings.Split(dotted, ".") {
		n, _ := new(big.Int).SetString(s, 10)
		arcs = append(arcs, n)
	}
	first := new(big.Int).Mul(arcs[0], big.NewInt(40))
	arcs = append([]*big.Int{first.Add(first, arcs[1])}, arcs[2:]...)
	var body []byte
	for _, n := range arcs {
		group := []byte{byte(new(big.Int).And(n, big.NewInt(127)).Int64())}
		for n = new(big.Int).Rsh(n, 7); n.Sign() > 0; n = new(big.Int).Rsh(n, 7) {
			group = append([]byte{byte(new(big.Int).And(n, big.NewInt(127)).Int64()) | 128}, group...)
		}
		body = append(body, group...)
	}
	return tlv(6, body)
}

// Reading. Input is untrusted, so every length is checked.

type node struct {
	tag        byte
	full, body []byte
}

func parse(b []byte) *node { return parseAt(b, 0) }

func parseAt(b []byte, depth int) *node {
	if depth >= 40 || len(b) < 2 || b[0]&0x1f == 0x1f {
		return nil
	}
	l, i := int(b[1]), 2
	switch {
	case l == 0x80:
		// No length given: older signing software still writes this.
		if b[0]&0x20 == 0 {
			return nil
		}
		for {
			if i+2 > len(b) {
				return nil
			}
			if b[i] == 0 && b[i+1] == 0 {
				return &node{b[0], b[:i+2], b[2:i]}
			}
			child := parseAt(b[i:], depth+1)
			if child == nil {
				return nil
			}
			i += len(child.full)
		}
	case l > 0x80:
		n := l & 0x7f
		if n > 4 || n > len(b)-i {
			return nil
		}
		l = 0
		for _, c := range b[i : i+n] {
			l = l<<8 | int(c)
		}
		i += n
	}
	if l > len(b)-i {
		return nil
	}
	return &node{b[0], b[:i+l], b[i : i+l]}
}

// children is empty for anything unreadable. It works on nil, so lookups can be chained.
func (n *node) children() []*node {
	if n == nil || n.tag&0x20 == 0 {
		return nil
	}
	var out []*node
	for b := n.body; len(b) > 0; {
		c := parse(b)
		if c == nil {
			return nil
		}
		out = append(out, c)
		b = b[len(c.full):]
	}
	return out
}

func (n *node) child(i int) *node {
	if c := n.children(); i < len(c) {
		return c[i]
	}
	return nil
}

func (n *node) is(raw []byte) bool { return n != nil && bytes.Equal(n.full, raw) }

// octets may be split into pieces.
func (n *node) octets() []byte {
	if n == nil {
		return nil
	}
	if n.tag&0x20 == 0 {
		return n.body
	}
	var out []byte
	for _, c := range n.children() {
		out = append(out, c.body...)
	}
	return out
}

func (n *node) bits() []byte {
	if n == nil || len(n.body) == 0 {
		return nil
	}
	return n.body[1:]
}

func (n *node) text() string {
	if n == nil {
		return ""
	}
	switch n.tag {
	case 12, 19, 22, 18, 26:
		return strings.ToValidUTF8(string(n.body), "?")
	case 20:
		r := make([]rune, len(n.body))
		for i, c := range n.body {
			r[i] = rune(c)
		}
		return string(r)
	case 30:
		u := make([]uint16, len(n.body)/2)
		for i := range u {
			u[i] = uint16(n.body[2*i])<<8 | uint16(n.body[2*i+1])
		}
		return string(utf16.Decode(u))
	}
	return ""
}

func (n *node) time() (t time.Time, ok bool) {
	if n == nil || n.tag != 23 && n.tag != 24 {
		return t, false
	}
	if _, err := asn1.Unmarshal(n.full, &t); err != nil {
		return t, false
	}
	return t, true
}
