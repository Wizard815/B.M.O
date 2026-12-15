package runner

import (
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"math/bits"
)

// DecodeXWD reads a screen dump from `xwd -root` (ZPixmap, TrueColor,
// 16/24/32 bits a pixel), the only kind Xvfb gives. It is how the build
// runner takes screenshots without Godot.
func DecodeXWD(b []byte) (*image.RGBA, error) {
	if len(b) < 100 {
		return nil, fmt.Errorf("xwd: too short")
	}
	f := func(i int) uint32 { return binary.BigEndian.Uint32(b[i*4:]) }
	headerSize, version, format := f(0), f(1), f(2)
	w, h := int(f(4)), int(f(5))
	byteOrder, bpp, bpl := f(7), int(f(11)), int(f(12))
	rm, gm, bm := f(14), f(15), f(16) // f(13) is the visual class
	ncolors := int(f(19))
	if version != 7 || format != 2 {
		return nil, fmt.Errorf("xwd: version %d format %d not supported", version, format)
	}
	if w <= 0 || h <= 0 || w > 16384 || h > 16384 || (bpp != 16 && bpp != 24 && bpp != 32) {
		return nil, fmt.Errorf("xwd: %dx%d at %d bits not supported", w, h, bpp)
	}
	off := int(headerSize) + ncolors*12
	if off < 0 || bpl < w*bpp/8 || off+h*bpl > len(b) {
		return nil, fmt.Errorf("xwd: short pixel data")
	}
	chan8 := func(v, mask uint32) uint8 {
		if mask == 0 {
			return 0
		}
		shift := bits.TrailingZeros32(mask)
		width := bits.OnesCount32(mask)
		x := (v & mask) >> shift
		if width >= 8 {
			return uint8(x >> (width - 8))
		}
		return uint8(x * 255 / ((1 << width) - 1))
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	step := bpp / 8
	for y := 0; y < h; y++ {
		row := b[off+y*bpl:]
		for x := 0; x < w; x++ {
			p := row[x*step : x*step+step]
			var v uint32
			for i := 0; i < step; i++ {
				if byteOrder == 0 { // LSBFirst
					v |= uint32(p[i]) << (8 * i)
				} else {
					v = v<<8 | uint32(p[i])
				}
			}
			img.SetRGBA(x, y, color.RGBA{chan8(v, rm), chan8(v, gm), chan8(v, bm), 255})
		}
	}
	return img, nil
}

// Fit scales img down (box average) to fit w x h; smaller images are kept.
func Fit(img *image.RGBA, w, h int) *image.RGBA {
	sw, sh := img.Bounds().Dx(), img.Bounds().Dy()
	if sw <= w && sh <= h {
		return img
	}
	scale := float64(sw) / float64(w)
	if s := float64(sh) / float64(h); s > scale {
		scale = s
	}
	dw, dh := int(float64(sw)/scale), int(float64(sh)/scale)
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		y0, y1 := y*sh/dh, (y+1)*sh/dh
		for x := 0; x < dw; x++ {
			x0, x1 := x*sw/dw, (x+1)*sw/dw
			var r, g, b, n uint32
			for yy := y0; yy < y1; yy++ {
				for xx := x0; xx < x1; xx++ {
					c := img.RGBAAt(xx, yy)
					r, g, b, n = r+uint32(c.R), g+uint32(c.G), b+uint32(c.B), n+1
				}
			}
			if n > 0 {
				out.SetRGBA(x, y, color.RGBA{uint8(r / n), uint8(g / n), uint8(b / n), 255})
			}
		}
	}
	return out
}

// Stats says how varied a frame is, like Godot MCP Runtime's screenshot
// stats: the share of the most common colour, how many colours (on a
// grid), and whether it looks blank.
func Stats(img *image.RGBA) map[string]any {
	seen := map[color.RGBA]int{}
	n := 0
	bd := img.Bounds()
	for y := bd.Min.Y; y < bd.Max.Y; y += max(1, bd.Dy()/60) {
		for x := bd.Min.X; x < bd.Max.X; x += max(1, bd.Dx()/80) {
			seen[img.RGBAAt(x, y)]++
			n++
		}
	}
	top := 0
	for _, c := range seen {
		top = max(top, c)
	}
	dominant := 0.0
	if n > 0 {
		dominant = float64(top) / float64(n)
	}
	return map[string]any{"distinct": len(seen), "dominant": dominant, "likelyBlank": len(seen) <= 2 && dominant > 0.98}
}

// Signature is a cheap fingerprint of a frame, to see whether the screen
// changed.
func Signature(img *image.RGBA) uint64 {
	var hsh uint64 = 1469598103934665603
	bd := img.Bounds()
	for y := bd.Min.Y; y < bd.Max.Y; y += max(1, bd.Dy()/48) {
		for x := bd.Min.X; x < bd.Max.X; x += max(1, bd.Dx()/64) {
			c := img.RGBAAt(x, y)
			for _, v := range []uint8{c.R >> 3, c.G >> 3, c.B >> 3} {
				hsh ^= uint64(v)
				hsh *= 1099511628211
			}
		}
	}
	return hsh
}
