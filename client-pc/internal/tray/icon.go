package tray

import (
	"bytes"
	"encoding/binary"
)

// Icon builds a 16x16 32bpp ICO in memory for the notification area.
func Icon() []byte {
	const w, h = 16, 16
	xorSize := w * h * 4
	andRow := ((w + 31) / 32) * 4
	andSize := andRow * h
	imgSize := 40 + xorSize + andSize

	var buf bytes.Buffer
	// ICONDIR
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	// ICONDIRENTRY
	buf.WriteByte(w)
	buf.WriteByte(h)
	buf.WriteByte(0)
	buf.WriteByte(0)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(32))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(imgSize))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(6+16))
	// BITMAPINFOHEADER (height doubled for XOR + AND masks)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(40))
	_ = binary.Write(&buf, binary.LittleEndian, int32(w))
	_ = binary.Write(&buf, binary.LittleEndian, int32(h*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(32))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(xorSize+andSize))
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	// XOR bitmap, bottom-up BGRA. Draw a blue rounded square with a white H.
	for y := h - 1; y >= 0; y-- {
		for x := 0; x < w; x++ {
			b, g, r, a := uint8(0x2b), uint8(0x7a), uint8(0xd6), uint8(0xff)
			border := x == 0 || y == 0 || x == w-1 || y == h-1
			if border {
				a = 0x00
			}
			onH := (x >= 4 && x <= 5 || x >= 10 && x <= 11) && y >= 4 && y <= 11
			crossbar := y >= 7 && y <= 8 && x >= 4 && x <= 11
			if onH || crossbar {
				b, g, r = 0xff, 0xff, 0xff
			}
			buf.WriteByte(b)
			buf.WriteByte(g)
			buf.WriteByte(r)
			buf.WriteByte(a)
		}
	}
	// AND mask (all zeros = opaque)
	buf.Write(make([]byte, andSize))
	return buf.Bytes()
}
