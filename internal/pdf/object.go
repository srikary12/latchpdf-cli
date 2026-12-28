// Package pdf reads and writes PDF structure. Files are untrusted, so nothing here may panic or run away.
package pdf

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

// An Object is nil, bool, int, Real, String, Name, Array, Dict, Ref or *Stream.
type Object any

type (
	Real   string // as written in the file
	String []byte
	Name   string
	Array  []Object
	Dict   map[Name]Object
	Ref    struct{ Num, Gen int }
	Stream struct {
		Dict  Dict
		Data  []byte // for new streams
		start int    // for streams in a file
	}
)

var (
	ErrDamaged   = errors.New("this file couldn't be read. It may be damaged or not a PDF")
	ErrEncrypted = errors.New("this PDF is protected with a password. Unlock it first with \"latchpdf unlock\"")
)

func DictOf(o Object) Dict {
	switch v := o.(type) {
	case Dict:
		return v
	case *Stream:
		return v.Dict
	}
	return nil
}

func Number(o Object) (float64, bool) {
	switch v := o.(type) {
	case int:
		return float64(v), true
	case Real:
		f, err := strconv.ParseFloat(string(v), 64)
		return f, err == nil
	}
	return 0, false
}

// Float writes a number the way PDF expects, without exponents.
func Float(f float64) Real { return Real(strconv.FormatFloat(f, 'f', 4, 64)) }

// Text strings are UTF-16 or UTF-8 when marked, otherwise close enough to Latin-1.
func Text(o Object) string {
	s, _ := o.(String)
	if b, ok := bytes.CutPrefix(s, []byte{0xFE, 0xFF}); ok {
		u := make([]uint16, len(b)/2)
		for i := range u {
			u[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
		}
		return string(utf16.Decode(u))
	}
	if b, ok := bytes.CutPrefix(s, []byte{0xEF, 0xBB, 0xBF}); ok {
		return string(b)
	}
	r := make([]rune, len(s))
	for i, c := range s {
		r[i] = rune(c)
	}
	return string(r)
}

func NewText(s string) String {
	out := String{0xFE, 0xFF}
	for _, u := range utf16.Encode([]rune(s)) {
		out = append(out, byte(u>>8), byte(u))
	}
	return out
}

func (d Dict) Clone() Dict {
	out := make(Dict, len(d))
	for k, v := range d {
		out[k] = v
	}
	return out
}

func (d Dict) Without(keys ...Name) Dict {
	out := d.Clone()
	for _, k := range keys {
		delete(out, k)
	}
	return out
}

func (d Dict) keys() []Name {
	keys := make([]Name, 0, len(d))
	for k := range d {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}

// Write turns an object into PDF syntax. A stream is written as its dictionary.
func Write(o Object) string {
	var b strings.Builder
	write(&b, o)
	return b.String()
}

func write(b *strings.Builder, o Object) {
	switch v := o.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(v))
	case int:
		b.WriteString(strconv.Itoa(v))
	case Real:
		b.WriteString(string(v))
	case String:
		b.WriteString("<" + hex.EncodeToString(v) + ">")
	case Name:
		b.WriteByte('/')
		for i := 0; i < len(v); i++ {
			if c := v[i]; c > 32 && c < 127 && !strings.ContainsRune("#%()<>[]{}/", rune(c)) {
				b.WriteByte(c)
			} else {
				fmt.Fprintf(b, "#%02x", c)
			}
		}
	case Array:
		b.WriteByte('[')
		for i, x := range v {
			if i > 0 {
				b.WriteByte(' ')
			}
			write(b, x)
		}
		b.WriteByte(']')
	case Dict:
		b.WriteString("<<")
		for _, k := range v.keys() {
			write(b, k)
			b.WriteByte(' ')
			write(b, v[k])
		}
		b.WriteString(">>")
	case *Stream:
		write(b, v.Dict)
	case Ref:
		fmt.Fprintf(b, "%d %d R", v.Num, v.Gen)
	default:
		panic(fmt.Sprintf("not a PDF object: %T", o))
	}
}

// Equal compares objects by value. Streams are never equal.
func Equal(a, b Object) bool {
	switch x := a.(type) {
	case String:
		y, ok := b.(String)
		return ok && bytes.Equal(x, y)
	case Array:
		y, ok := b.(Array)
		return ok && slices.EqualFunc(x, y, func(p, q Object) bool { return Equal(p, q) })
	case Dict:
		y, ok := b.(Dict)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, ok := y[k]
			if !ok || !Equal(v, w) {
				return false
			}
		}
		return true
	case *Stream:
		return false
	}
	switch b.(type) {
	case String, Array, Dict, *Stream:
		return false
	}
	return a == b
}

// Lexer reads PDF syntax.
type Lexer struct {
	B []byte
	I int
}

func isSpace(c byte) bool     { return c == 32 || c == 9 || c == 10 || c == 12 || c == 13 || c == 0 }
func isDelimiter(c byte) bool { return strings.IndexByte("()<>[]{}/%", c) >= 0 }

func (l *Lexer) SkipSpace() {
	for l.I < len(l.B) {
		if isSpace(l.B[l.I]) {
			l.I++
		} else if l.B[l.I] == '%' {
			for l.I < len(l.B) && l.B[l.I] != 10 && l.B[l.I] != 13 {
				l.I++
			}
		} else {
			return
		}
	}
}

func (l *Lexer) Word() string {
	l.SkipSpace()
	s := l.I
	for l.I < len(l.B) && !isSpace(l.B[l.I]) && !isDelimiter(l.B[l.I]) && l.I-s < 64 {
		l.I++
	}
	return string(l.B[s:l.I])
}

func (l *Lexer) take(s string) bool {
	l.SkipSpace()
	if l.I > len(l.B) || !bytes.HasPrefix(l.B[l.I:], []byte(s)) {
		return false
	}
	l.I += len(s)
	return true
}

// number accepts only whole numbers short enough that later arithmetic can't overflow.
func number(s string) (int, bool) {
	if len(s) == 0 || len(s) > 12 {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

func (l *Lexer) Object() (Object, error) { return l.object(0) }

func (l *Lexer) object(depth int) (Object, error) {
	l.SkipSpace()
	if depth >= 60 || l.I >= len(l.B) {
		return nil, ErrDamaged
	}
	switch c := l.B[l.I]; {
	case c == '/':
		return l.name(), nil
	case c == '(':
		return l.literal()
	case c == '[':
		l.I++
		a := Array{}
		for !l.take("]") {
			o, err := l.object(depth + 1)
			if err != nil {
				return nil, err
			}
			a = append(a, o)
		}
		return a, nil
	case c == '<' && l.I+1 < len(l.B) && l.B[l.I+1] == '<':
		l.I += 2
		d := Dict{}
		for !l.take(">>") {
			if l.I >= len(l.B) || l.B[l.I] != '/' {
				return nil, ErrDamaged
			}
			k := l.name()
			o, err := l.object(depth + 1)
			if err != nil {
				return nil, err
			}
			d[k] = o
		}
		return d, nil
	case c == '<':
		n := bytes.IndexByte(l.B[l.I:], '>')
		if n < 0 {
			return nil, ErrDamaged
		}
		s, ok := unhex(l.B[l.I+1 : l.I+n])
		if !ok {
			return nil, ErrDamaged
		}
		l.I += n + 1
		return String(s), nil
	}
	w := l.Word()
	if n, ok := number(w); ok {
		mark := l.I
		if n >= 0 {
			if g, ok := number(l.Word()); ok && g >= 0 && l.Word() == "R" {
				return Ref{n, g}, nil
			}
		}
		l.I = mark
		return n, nil
	}
	switch w {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null":
		return nil, nil
	}
	if w == "" || strings.Trim(w, "+-.0123456789") != "" {
		return nil, ErrDamaged
	}
	return Real(w), nil
}

func hexDigit(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	}
	return 0, false
}

func unhex(s []byte) ([]byte, bool) {
	out := make([]byte, 0, len(s)/2+1)
	var high byte
	half := false
	for _, c := range s {
		if isSpace(c) {
			continue
		}
		v, ok := hexDigit(c)
		if !ok {
			return nil, false
		}
		if half {
			out = append(out, high<<4|v)
		}
		high, half = v, !half
	}
	if half {
		out = append(out, high<<4)
	}
	return out, true
}

func (l *Lexer) name() Name {
	l.I++
	var s []byte
	for l.I < len(l.B) && !isSpace(l.B[l.I]) && !isDelimiter(l.B[l.I]) {
		if l.B[l.I] == '#' && l.I+2 < len(l.B) {
			a, ok1 := hexDigit(l.B[l.I+1])
			b, ok2 := hexDigit(l.B[l.I+2])
			if ok1 && ok2 {
				s = append(s, a<<4|b)
				l.I += 3
				continue
			}
		}
		s = append(s, l.B[l.I])
		l.I++
	}
	return Name(s)
}

func (l *Lexer) literal() (Object, error) {
	l.I++
	out := String{}
	depth := 1
	for l.I < len(l.B) {
		c := l.B[l.I]
		l.I++
		switch c {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return out, nil
			}
		case '\\':
			if l.I >= len(l.B) {
				return nil, ErrDamaged
			}
			e := l.B[l.I]
			l.I++
			switch e {
			case 'n':
				c = 10
			case 'r':
				c = 13
			case 't':
				c = 9
			case 'b':
				c = 8
			case 'f':
				c = 12
			case 13:
				if l.I < len(l.B) && l.B[l.I] == 10 {
					l.I++
				}
				continue
			case 10:
				continue
			case '0', '1', '2', '3', '4', '5', '6', '7':
				v := int(e - '0')
				for n := 1; n < 3 && l.I < len(l.B) && l.B[l.I] >= '0' && l.B[l.I] <= '7'; n++ {
					v = v*8 + int(l.B[l.I]-'0')
					l.I++
				}
				c = byte(v)
			default:
				c = e
			}
		}
		out = append(out, c)
	}
	return nil, ErrDamaged
}
