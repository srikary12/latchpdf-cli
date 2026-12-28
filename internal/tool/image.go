package tool

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/bmp"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	"github.com/srikary12/latchpdf-cli/internal/pdf"
)

// Picture opens a photo the right way up, no larger than limit on its longest side.
func Picture(data []byte, limit int) (image.Image, error) {
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		if len(data) > 12 && string(data[4:8]) == "ftyp" {
			return nil, errors.New("HEIC and AVIF photos can't be opened. Save it as a JPEG or PNG first")
		}
		return nil, errors.New("this isn't a picture that can be opened")
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > 200_000_000/config.Height {
		return nil, errors.New("this picture is too large")
	}
	m, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("this picture is damaged")
	}
	b := m.Bounds()
	w, h := b.Dx(), b.Dy()
	if k := float64(limit) / float64(max(w, h)); k < 1 {
		w, h = max(1, int(float64(w)*k)), max(1, int(float64(h)*k))
	}
	small := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(small, small.Rect, m, b, draw.Src, nil)
	return turn(small, orientation(data)), nil
}

// turn undoes how the camera was held, as recorded in the photo.
func turn(m *image.RGBA, way int) *image.RGBA {
	if way < 2 || way > 8 {
		return m
	}
	w, h := m.Rect.Dx(), m.Rect.Dy()
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	if way > 4 {
		out = image.NewRGBA(image.Rect(0, 0, h, w))
	}
	for y := range h {
		for x := range w {
			nx, ny := x, y
			switch way {
			case 2:
				nx = w - 1 - x
			case 3:
				nx, ny = w-1-x, h-1-y
			case 4:
				ny = h - 1 - y
			case 5:
				nx, ny = y, x
			case 6:
				nx, ny = h-1-y, x
			case 7:
				nx, ny = h-1-y, w-1-x
			case 8:
				nx, ny = y, w-1-x
			}
			out.SetRGBA(nx, ny, m.RGBAAt(x, y))
		}
	}
	return out
}

// orientation reads one number from a JPEG's EXIF data.
func orientation(b []byte) int {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return 1
	}
	for i := 2; i+4 <= len(b) && b[i] == 0xFF; {
		size := int(binary.BigEndian.Uint16(b[i+2:]))
		end := i + 2 + size
		if b[i+1] == 0xDA || size < 2 || end > len(b) {
			break
		}
		part := b[i+4 : end]
		i = end
		if b[i-2-size+1] != 0xE1 || !bytes.HasPrefix(part, []byte("Exif\x00\x00")) || len(part) < 14 {
			continue
		}
		t := part[6:]
		var order binary.ByteOrder = binary.LittleEndian
		if t[0] == 'M' {
			order = binary.BigEndian
		}
		at := int(order.Uint32(t[4:]))
		if at < 0 || at+2 > len(t) {
			return 1
		}
		for n := range int(order.Uint16(t[at:])) {
			e := at + 2 + 12*n
			if e+12 > len(t) {
				break
			}
			if order.Uint16(t[e:]) == 0x0112 {
				return int(order.Uint16(t[e+8:]))
			}
		}
		return 1
	}
	return 1
}

// Photo stores a picture for a page, on white, at a sensible file size.
func Photo(m image.Image, w, h float64) (*pdf.Picture, error) {
	flat := image.NewRGBA(image.Rect(0, 0, m.Bounds().Dx(), m.Bounds().Dy()))
	draw.Draw(flat, flat.Rect, image.White, image.Point{}, draw.Src)
	draw.Draw(flat, flat.Rect, m, m.Bounds().Min, draw.Over)
	var b bytes.Buffer
	if err := jpeg.Encode(&b, flat, &jpeg.Options{Quality: 92}); err != nil {
		return nil, err
	}
	return &pdf.Picture{Width: w, Height: h, Stream: &pdf.Stream{Data: b.Bytes(), Dict: pdf.Dict{
		"Type": pdf.Name("XObject"), "Subtype": pdf.Name("Image"), "Width": flat.Rect.Dx(), "Height": flat.Rect.Dy(),
		"ColorSpace": pdf.Name("DeviceRGB"), "BitsPerComponent": 8, "Filter": pdf.Name("DCTDecode")}}}, nil
}

// PhotoPage turns a photo or scan into a page no larger than A4.
func PhotoPage(data []byte) (*pdf.Picture, error) {
	m, err := Picture(data, 3000)
	if err != nil {
		return nil, err
	}
	w, h := float64(m.Bounds().Dx()), float64(m.Bounds().Dy())
	k := min(1, 842/max(w, h), 595/min(w, h))
	return Photo(m, w*k, h*k)
}
