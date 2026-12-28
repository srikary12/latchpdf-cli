package pdf

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"encoding/ascii85"
	"io"

	"golang.org/x/image/tiff/lzw"
)

const largest = 512 << 20 // no stream may unpack to more than this

// Decoded undoes a stream's filters. It fails for picture formats.
func (f *File) Decoded(s *Stream) ([]byte, error) {
	data, err := f.Raw(s)
	if err != nil {
		return nil, err
	}
	filters, parms := f.Filters(s.Dict)
	for i, name := range filters {
		if data, err = unfilter(name, data); err != nil {
			return nil, err
		}
		if name == "FlateDecode" || name == "LZWDecode" {
			if data, err = f.unpredict(data, parms[i]); err != nil {
				return nil, err
			}
		}
	}
	return data, nil
}

// Filters lists a stream's filters with the settings for each.
func (f *File) Filters(d Dict) (names []Name, parms []Dict) {
	full := map[Name]Name{"Fl": "FlateDecode", "LZW": "LZWDecode", "A85": "ASCII85Decode", "AHx": "ASCIIHexDecode", "RL": "RunLengthDecode", "DCT": "DCTDecode"}
	list := f.Array(d["Filter"])
	if n := f.Name(d["Filter"]); n != "" {
		list = Array{n}
	}
	settings := f.Array(d["DecodeParms"])
	if p := f.Dict(d["DecodeParms"]); p != nil {
		settings = Array{p}
	}
	for i, x := range list {
		n := f.Name(x)
		if long, ok := full[n]; ok {
			n = long
		}
		var p Dict
		if i < len(settings) {
			p = f.Dict(settings[i])
		}
		names, parms = append(names, n), append(parms, p)
	}
	return
}

func unfilter(name Name, data []byte) ([]byte, error) {
	read := func(r io.Reader) ([]byte, error) {
		out, err := io.ReadAll(io.LimitReader(r, largest+1))
		// Many files end their compressed data early or badly. Keep what could be read.
		if len(out) == 0 && err != nil && err != io.EOF || len(out) > largest {
			return nil, ErrDamaged
		}
		return out, nil
	}
	switch name {
	case "FlateDecode":
		if len(data) < 3 {
			return nil, ErrDamaged
		}
		return read(flate.NewReader(bytes.NewReader(data[2:])))
	case "LZWDecode":
		return read(lzw.NewReader(bytes.NewReader(data), lzw.MSB, 8))
	case "ASCII85Decode":
		if i := bytes.IndexByte(data, '~'); i >= 0 {
			data = data[:i]
		}
		return read(ascii85.NewDecoder(bytes.NewReader(bytes.TrimPrefix(bytes.TrimSpace(data), []byte("<~")))))
	case "ASCIIHexDecode":
		if i := bytes.IndexByte(data, '>'); i >= 0 {
			data = data[:i]
		}
		out, ok := unhex(data)
		if !ok {
			return nil, ErrDamaged
		}
		return out, nil
	case "RunLengthDecode":
		var out []byte
		for i := 0; i < len(data) && data[i] != 128 && len(out) < largest; {
			n := int(data[i])
			i++
			if n < 128 {
				end := min(i+n+1, len(data))
				out = append(out, data[i:end]...)
				i = end
			} else if i < len(data) {
				out = append(out, bytes.Repeat(data[i:i+1], 257-n)...)
				i++
			}
		}
		return out, nil
	}
	return nil, ErrDamaged
}

func (f *File) unpredict(data []byte, p Dict) ([]byte, error) {
	get := func(k Name, fallback int) int {
		if n, ok := f.Int(p[k]); ok {
			return n
		}
		return fallback
	}
	predictor := get("Predictor", 1)
	if predictor == 1 {
		return data, nil
	}
	colors, bits, columns := get("Colors", 1), get("BitsPerComponent", 8), get("Columns", 1)
	if colors < 1 || colors > 32 || bits < 1 || bits > 16 || columns < 1 || columns > 1_000_000 {
		return nil, ErrDamaged
	}
	step, wide := max(1, colors*bits/8), (colors*bits*columns+7)/8
	if predictor == 2 {
		if bits != 8 {
			return nil, ErrDamaged
		}
		out := bytes.Clone(data)
		for y := 0; y+wide <= len(out); y += wide {
			for x := step; x < wide; x++ {
				out[y+x] += out[y+x-step]
			}
		}
		return out, nil
	}
	out := make([]byte, 0, len(data))
	above := make([]byte, wide)
	for i := 0; i+1 < len(data); i += wide + 1 {
		kind := data[i]
		row := make([]byte, wide)
		copy(row, data[i+1:min(len(data), i+1+wide)])
		for x := range row {
			var left, corner int
			if x >= step {
				left, corner = int(row[x-step]), int(above[x-step])
			}
			up := int(above[x])
			switch kind {
			case 0:
			case 1:
				row[x] += byte(left)
			case 2:
				row[x] += byte(up)
			case 3:
				row[x] += byte((left + up) / 2)
			case 4:
				e := left + up - corner
				a, b, c := abs(e-left), abs(e-up), abs(e-corner)
				if a <= b && a <= c {
					row[x] += byte(left)
				} else if b <= c {
					row[x] += byte(up)
				} else {
					row[x] += byte(corner)
				}
			default:
				return nil, ErrDamaged
			}
		}
		out = append(out, row...)
		above = row
	}
	return out, nil
}

func abs(n int) int { return max(n, -n) }

func Deflate(data []byte) []byte {
	var b bytes.Buffer
	w, _ := zlib.NewWriterLevel(&b, zlib.BestCompression)
	w.Write(data)
	w.Close()
	return b.Bytes()
}
