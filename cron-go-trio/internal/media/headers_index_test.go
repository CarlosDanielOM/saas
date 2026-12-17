package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func buildGIF(width, height uint16, frames []struct {
	delayCS uint16
	alpha   bool
	lct     bool
}) []byte {
	var buf bytes.Buffer
	buf.WriteString("GIF89a")
	_ = binary.Write(&buf, binary.LittleEndian, width)
	_ = binary.Write(&buf, binary.LittleEndian, height)
	// Global color table flag (0x80) with size=0 -> 2 colors = 6 bytes.
	buf.Write([]byte{0x80, 0x00, 0x00})
	buf.Write(make([]byte, 6))

	for _, f := range frames {
		// Graphic Control Extension
		flags := byte(0)
		if f.alpha {
			flags = 0x01
		}
		buf.Write([]byte{0x21, 0xf9, 0x04, flags})
		_ = binary.Write(&buf, binary.LittleEndian, f.delayCS)
		buf.Write([]byte{0x00, 0x00}) // transparent index + block terminator

		// Image Descriptor
		buf.WriteByte(0x2c)
		buf.Write(make([]byte, 8)) // left, top, w, h
		if f.lct {
			buf.WriteByte(0x80) // local color table: 6 bytes
			buf.Write(make([]byte, 6))
		} else {
			buf.WriteByte(0x00)
		}
		buf.WriteByte(0x02)        // LZW minimum code size
		buf.Write([]byte{2, 1, 2}) // one data sub-block
		buf.WriteByte(0x00)        // sub-block terminator
	}
	buf.WriteByte(0x3b) // trailer
	return buf.Bytes()
}

func pngChunk(chunkType string, data []byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(data)))
	buf.WriteString(chunkType)
	buf.Write(data)
	buf.Write([]byte{0, 0, 0, 0}) // CRC placeholder (header parser does not check CRC)
	return buf.Bytes()
}

func buildPNG(width, height uint32, colorType byte, extraChunks ...[]byte) []byte {
	var buf bytes.Buffer
	buf.Write(pngSignature)
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8
	ihdr[9] = colorType
	buf.Write(pngChunk("IHDR", ihdr))
	for _, ch := range extraChunks {
		buf.Write(ch)
	}
	buf.Write(pngChunk("IDAT", []byte{1, 2, 3}))
	buf.Write(pngChunk("IEND", nil))
	return buf.Bytes()
}

func buildWebP(width, height int, alpha, animated bool, durationsMs []int) []byte {
	var body bytes.Buffer
	body.WriteString("WEBP")

	// VP8X chunk (10 bytes)
	vp8x := make([]byte, 10)
	if alpha {
		vp8x[0] |= 0x10
	}
	if animated {
		vp8x[0] |= 0x02
	}
	w := uint32(width - 1)
	h := uint32(height - 1)
	vp8x[4], vp8x[5], vp8x[6] = byte(w), byte(w>>8), byte(w>>16)
	vp8x[7], vp8x[8], vp8x[9] = byte(h), byte(h>>8), byte(h>>16)
	body.WriteString("VP8X")
	_ = binary.Write(&body, binary.LittleEndian, uint32(len(vp8x)))
	body.Write(vp8x)

	if animated {
		body.WriteString("ANIM")
		_ = binary.Write(&body, binary.LittleEndian, uint32(6))
		body.Write(make([]byte, 6))
		for _, ms := range durationsMs {
			// 17-byte odd payload to exercise RIFF 2-byte padding.
			anmf := make([]byte, 17)
			v := uint32(ms)
			anmf[12], anmf[13], anmf[14] = byte(v), byte(v>>8), byte(v>>16)
			body.WriteString("ANMF")
			_ = binary.Write(&body, binary.LittleEndian, uint32(len(anmf)))
			body.Write(anmf)
			body.WriteByte(0x00) // RIFF pad byte
		}
	}

	var out bytes.Buffer
	out.WriteString("RIFF")
	_ = binary.Write(&out, binary.LittleEndian, uint32(body.Len()))
	out.Write(body.Bytes())
	return out.Bytes()
}

func mp4Box(boxType string, size uint32, size64 uint64) []byte {
	if size == 1 {
		b := make([]byte, 16)
		binary.BigEndian.PutUint32(b[0:4], 1)
		copy(b[4:8], boxType)
		binary.BigEndian.PutUint64(b[8:16], size64)
		return b
	}
	b := make([]byte, 8)
	binary.BigEndian.PutUint32(b[0:4], size)
	copy(b[4:8], boxType)
	return b
}

func TestReadMediaHeadersValidAndMalformed(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	t.Run("playlists with and without UTF-8 BOM", func(t *testing.T) {
		cases := [][]byte{
			[]byte("#EXTM3U\n#EXT-X-VERSION:3\n"),
			append(append([]byte(nil), utf8BOM...), []byte("#EXTM3U\nhello")...),
			[]byte("ffconcat version 1.0\nfile 'a.mp4'\n"),
			append(append([]byte(nil), utf8BOM...), []byte("ffconcat version 1.0\n")...),
		}
		for i, raw := range cases {
			p := filepath.Join(dir, "playlist-"+string(rune('a'+i))+".mp4")
			if err := os.WriteFile(p, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			facts, err := ReadMediaHeaders(ctx, p)
			if err != nil {
				t.Fatalf("case %d unexpected error: %v", i, err)
			}
			if !facts.Playlist {
				t.Fatalf("case %d expected playlist=true", i)
			}
		}
	})

	t.Run("GIF multi-frame with alpha and local color table", func(t *testing.T) {
		raw := buildGIF(320, 240, []struct {
			delayCS uint16
			alpha   bool
			lct     bool
		}{
			{delayCS: 15, alpha: false, lct: true},
			{delayCS: 25, alpha: true, lct: false},
		})
		p := filepath.Join(dir, "anim.gif")
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		facts, err := ReadMediaHeaders(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if facts.ImageFormat != "gif" || facts.Width != 320 || facts.Height != 240 || !facts.Alpha || !facts.Animated {
			t.Fatalf("unexpected gif facts: %+v", facts)
		}
		if facts.Frames == nil || *facts.Frames != 2 {
			t.Fatalf("expected 2 frames, got %v", facts.Frames)
		}
		if len(facts.FrameDurationsMs) != 2 || facts.FrameDurationsMs[0] != 150 || facts.FrameDurationsMs[1] != 250 {
			t.Fatalf("unexpected durations: %v", facts.FrameDurationsMs)
		}
	})

	t.Run("malformed GIF errors", func(t *testing.T) {
		badBlock := []byte("GIF89a\x10\x00\x10\x00\x00\x00\x00\xff")
		p1 := filepath.Join(dir, "bad-block.gif")
		if err := os.WriteFile(p1, badBlock, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadMediaHeaders(ctx, p1); !errors.Is(err, ErrInvalidHeader) {
			t.Fatalf("expected ErrInvalidHeader, got %v", err)
		}

		badGCE := []byte("GIF89a\x10\x00\x10\x00\x00\x00\x00\x21\xf9\x03\x00\x00\x00\x00")
		p2 := filepath.Join(dir, "bad-gce.gif")
		if err := os.WriteFile(p2, badGCE, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadMediaHeaders(ctx, p2); !errors.Is(err, ErrInvalidHeader) {
			t.Fatalf("expected ErrInvalidHeader for bad GCE, got %v", err)
		}

		truncGIF := []byte("GIF89a\x10\x00\x10\x00\x00\x00\x00\x2c\x00\x00")
		p3 := filepath.Join(dir, "trunc.gif")
		if err := os.WriteFile(p3, truncGIF, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadMediaHeaders(ctx, p3); !errors.Is(err, ErrTruncatedHeader) {
			t.Fatalf("expected ErrTruncatedHeader, got %v", err)
		}
	})

	t.Run("APNG timing including zero denominator and tRNS alpha", func(t *testing.T) {
		actl := make([]byte, 8)
		binary.BigEndian.PutUint32(actl[0:4], 2)
		fctl1 := make([]byte, 26)
		binary.BigEndian.PutUint16(fctl1[20:22], 1)
		binary.BigEndian.PutUint16(fctl1[22:24], 30)
		fctl2 := make([]byte, 26)
		binary.BigEndian.PutUint16(fctl2[20:22], 5)
		binary.BigEndian.PutUint16(fctl2[22:24], 0) // defaults to 100 -> 50ms

		raw := buildPNG(64, 48, 3,
			pngChunk("tRNS", []byte{0}),
			pngChunk("acTL", actl),
			pngChunk("fcTL", fctl1),
			pngChunk("fcTL", fctl2),
		)
		p := filepath.Join(dir, "anim.png")
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		facts, err := ReadMediaHeaders(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if facts.ImageFormat != "png" || facts.Width != 64 || facts.Height != 48 || !facts.Alpha || !facts.Animated {
			t.Fatalf("unexpected png facts: %+v", facts)
		}
		if len(facts.FrameDurationsMs) != 2 || math.Abs(facts.FrameDurationsMs[0]-1000.0/30.0) > 1e-6 || facts.FrameDurationsMs[1] != 50 {
			t.Fatalf("unexpected APNG durations: %v", facts.FrameDurationsMs)
		}
	})

	t.Run("malformed PNG missing IHDR and truncated chunk", func(t *testing.T) {
		noIHDR := append(append([]byte(nil), pngSignature...), pngChunk("XXXX", make([]byte, 13))...)
		p1 := filepath.Join(dir, "no-ihdr.png")
		if err := os.WriteFile(p1, noIHDR, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadMediaHeaders(ctx, p1); !errors.Is(err, ErrInvalidHeader) {
			t.Fatalf("expected ErrInvalidHeader, got %v", err)
		}

		var trunc bytes.Buffer
		trunc.Write(pngSignature)
		trunc.Write(pngChunk("IHDR", make([]byte, 13)))
		_ = binary.Write(&trunc, binary.BigEndian, uint32(9999))
		trunc.WriteString("tRNS")
		trunc.Write([]byte{0, 0, 0, 0})
		p2 := filepath.Join(dir, "trunc-chunk.png")
		if err := os.WriteFile(p2, trunc.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadMediaHeaders(ctx, p2); !errors.Is(err, ErrTruncatedHeader) {
			t.Fatalf("expected ErrTruncatedHeader, got %v", err)
		}
	})

	t.Run("WebP animated headers, truncated RIFF, ISO brand, EBML DocType, tiny file", func(t *testing.T) {
		raw := buildWebP(640, 360, true, true, []int{40, 80, 120})
		p := filepath.Join(dir, "anim.webp")
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		facts, err := ReadMediaHeaders(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if facts.ImageFormat != "webp" || facts.Width != 640 || facts.Height != 360 || !facts.Alpha || !facts.Animated {
			t.Fatalf("unexpected webp facts: %+v", facts)
		}
		if facts.Frames == nil || *facts.Frames != 3 || len(facts.WebPDurationOffsets) != 3 {
			t.Fatalf("unexpected webp frames/offsets: %+v", facts)
		}

		// Truncated WebP RIFF
		pTrunc := filepath.Join(dir, "trunc.webp")
		if err := os.WriteFile(pTrunc, raw[:len(raw)-5], 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadMediaHeaders(ctx, pTrunc); !errors.Is(err, ErrTruncatedHeader) {
			t.Fatalf("expected ErrTruncatedHeader, got %v", err)
		}

		// ISO ftyp brand
		pISO := filepath.Join(dir, "brand.mov")
		if err := os.WriteFile(pISO, []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00"), 0o600); err != nil {
			t.Fatal(err)
		}
		isoFacts, err := ReadMediaHeaders(ctx, pISO)
		if err != nil || isoFacts.ISOBrand != "qt  " {
			t.Fatalf("expected qt brand, got %+v err=%v", isoFacts, err)
		}

		// EBML webm & matroska
		pWebm := filepath.Join(dir, "clip.webm")
		webmHdr := append([]byte{0x1a, 0x45, 0xdf, 0xa3, 0x9f, 0x42, 0x86, 0x81, 0x01, 0x00, 0x00, 0x00}, ebmlWebM...)
		if err := os.WriteFile(pWebm, webmHdr, 0o600); err != nil {
			t.Fatal(err)
		}
		webmFacts, err := ReadMediaHeaders(ctx, pWebm)
		if err != nil || webmFacts.EBMLType != ContainerWebM {
			t.Fatalf("expected webm, got %+v err=%v", webmFacts, err)
		}

		// Tiny <12 bytes file returns empty facts
		pTiny := filepath.Join(dir, "tiny.bin")
		if err := os.WriteFile(pTiny, []byte("short"), 0o600); err != nil {
			t.Fatal(err)
		}
		tinyFacts, err := ReadMediaHeaders(ctx, pTiny)
		if err != nil || tinyFacts.ImageFormat != "" || tinyFacts.Playlist {
			t.Fatalf("unexpected tiny facts: %+v err=%v", tinyFacts, err)
		}

		// Canceled context
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := ReadMediaHeaders(cctx, p); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}

func TestMoovAtEndBoundsAndEdgeCases(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "probe.mp4")
	index := mp4Box("moov", 8, 0)
	mediaBox := mp4Box("mdat", 8, 0)

	manyFree := make([][]byte, 0, 66)
	for i := 0; i < 64; i++ {
		manyFree = append(manyFree, mp4Box("free", 8, 0))
	}
	manyFree = append(manyFree, mediaBox, index)

	boolPtr := func(b bool) *bool { return &b }
	cases := []struct {
		name     string
		boxes    [][]byte
		expected *bool
	}{
		{"64-bit ftyp then mdat then moov", [][]byte{mp4Box("ftyp", 1, 16), mediaBox, index}, boolPtr(true)},
		{"moov then EOF mdat", [][]byte{index, mp4Box("mdat", 0, 0)}, boolPtr(false)},
		{"oversized box", [][]byte{index, mp4Box("mdat", 12345, 0)}, nil},
		{"box smaller than header", [][]byte{mp4Box("free", 4, 0), mediaBox, index}, nil},
		{"EOF box before media", [][]byte{mp4Box("free", 0, 0), mediaBox, index}, nil},
		{"over 64-box budget", manyFree, nil},
		{"64-bit uint64 overflow box", [][]byte{mp4Box("ftyp", 1, math.MaxUint64), mediaBox, index}, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var raw []byte
			for _, b := range tc.boxes {
				raw = append(raw, b...)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := MoovAtEnd(path)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if (got == nil) != (tc.expected == nil) || (got != nil && *got != *tc.expected) {
				t.Fatalf("got %v, want %v", got, tc.expected)
			}
		})
	}
}

func ebmlElem(id []byte, payload []byte) []byte {
	// Single-byte VINT size (<127)
	out := append([]byte(nil), id...)
	out = append(out, byte(0x80|len(payload)))
	out = append(out, payload...)
	return out
}

func TestWebMCuesAtFront(t *testing.T) {
	dir := t.TempDir()
	ebmlHdr := ebmlElem([]byte{0x1a, 0x45, 0xdf, 0xa3}, []byte{0x42, 0x86, 0x81, 0x01})
	cues := ebmlElem([]byte{0x1c, 0x53, 0xbb, 0x6b}, []byte{0x00, 0x01})
	cluster := ebmlElem([]byte{0x1f, 0x43, 0xb6, 0x75}, []byte{0x00, 0x01})

	// Cues before Cluster (known segment size)
	segFront := ebmlElem([]byte{0x18, 0x53, 0x80, 0x67}, append(append([]byte(nil), cues...), cluster...))
	pFront := filepath.Join(dir, "front.webm")
	if err := os.WriteFile(pFront, append(append([]byte(nil), ebmlHdr...), segFront...), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := WebMCuesAtFront(pFront); err != nil || !ok {
		t.Fatalf("expected cues at front=true, got %v err=%v", ok, err)
	}

	// Cluster before Cues
	segBack := ebmlElem([]byte{0x18, 0x53, 0x80, 0x67}, append(append([]byte(nil), cluster...), cues...))
	pBack := filepath.Join(dir, "back.webm")
	if err := os.WriteFile(pBack, append(append([]byte(nil), ebmlHdr...), segBack...), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := WebMCuesAtFront(pBack); err != nil || ok {
		t.Fatalf("expected cues at front=false, got %v err=%v", ok, err)
	}

	// Unknown-size Segment (0x01ffffffffffffff) with Cues before Cluster
	var segUnknown bytes.Buffer
	segUnknown.Write(ebmlHdr)
	segUnknown.Write([]byte{0x18, 0x53, 0x80, 0x67, 0x01, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	segUnknown.Write(cues)
	segUnknown.Write(cluster)
	pUnk := filepath.Join(dir, "unknown-seg.webm")
	if err := os.WriteFile(pUnk, segUnknown.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := WebMCuesAtFront(pUnk); err != nil || !ok {
		t.Fatalf("expected unknown-size segment cues at front=true, got %v err=%v", ok, err)
	}

	// Malformed zero byte ID
	pBad := filepath.Join(dir, "bad.webm")
	if err := os.WriteFile(pBad, []byte{0x00, 0x00, 0x00, 0x00}, 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, err := WebMCuesAtFront(pBad); err != nil || ok {
		t.Fatalf("expected malformed webm=false, got %v err=%v", ok, err)
	}
}

func TestPreserveAnimationTiming(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	// WebP initially has inaccurate ffmpeg durations [33, 33, 0]; source APNG is 3 frames at 1/30s.
	p := filepath.Join(dir, "anim.webp")
	if err := os.WriteFile(p, buildWebP(100, 100, true, true, []int{33, 33, 0}), 0o600); err != nil {
		t.Fatal(err)
	}
	facts, err := ReadMediaHeaders(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	source := Probe{
		Animated:         true,
		FrameDurationsMs: []float64{1000.0 / 30.0, 1000.0 / 30.0, 1000.0 / 30.0},
	}
	ok, err := PreserveAnimationTiming(ctx, p, source, facts.WebPDurationOffsets, facts.FrameDurationsMs)
	if err != nil || !ok {
		t.Fatalf("expected timing preserved, got ok=%v err=%v", ok, err)
	}
	after, err := ReadMediaHeaders(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	want := []float64{33, 34, 33}
	if len(after.FrameDurationsMs) != 3 || after.FrameDurationsMs[0] != want[0] || after.FrameDurationsMs[1] != want[1] || after.FrameDurationsMs[2] != want[2] {
		t.Fatalf("patched durations = %v, want %v", after.FrameDurationsMs, want)
	}

	// Out-of-range duration (> 24-bit max) returns false without modifying file.
	badProbe := Probe{FrameDurationsMs: []float64{float64(0xffffff + 1), 10, 10}}
	ok, err = PreserveAnimationTiming(ctx, p, badProbe, after.WebPDurationOffsets, after.FrameDurationsMs)
	if err != nil || ok {
		t.Fatalf("expected false for out-of-range duration, got ok=%v err=%v", ok, err)
	}

	// Mismatched frame count returns false.
	shortProbe := Probe{FrameDurationsMs: []float64{33, 34}}
	ok, err = PreserveAnimationTiming(ctx, p, shortProbe, after.WebPDurationOffsets, after.FrameDurationsMs)
	if err != nil || ok {
		t.Fatalf("expected false for mismatched frame count, got ok=%v err=%v", ok, err)
	}
}
