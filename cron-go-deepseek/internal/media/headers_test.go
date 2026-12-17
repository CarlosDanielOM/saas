package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeTempBytes(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func gifFrame(delayCentiseconds int, transparent bool) []byte {
	out := []byte{0x21, 0xf9, 0x04, 0x00, byte(delayCentiseconds), byte(delayCentiseconds >> 8), 0x00, 0x00}
	if transparent {
		out[3] = 0x01
	}
	out = append(out, 0x2c)
	descriptor := make([]byte, 9)
	out = append(out, descriptor...)
	out = append(out, 0x00, 0x00) // LZW minimum code size and block terminator
	return out
}

func buildGIF(frames ...[]byte) []byte {
	header := make([]byte, 13)
	copy(header, "GIF89a")
	binary.LittleEndian.PutUint16(header[6:8], 320)
	binary.LittleEndian.PutUint16(header[8:10], 240)
	header[10] = 0
	out := append(header, 0x21, 0xfe, 0x00) // comment extension with empty data sub-block
	for _, frame := range frames {
		out = append(out, frame...)
	}
	return append(out, 0x3b)
}

func pngHeader(width, height uint32, colorType byte) []byte {
	out := make([]byte, 33)
	copy(out, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	binary.BigEndian.PutUint32(out[8:12], 13)
	copy(out[12:16], "IHDR")
	binary.BigEndian.PutUint32(out[16:20], width)
	binary.BigEndian.PutUint32(out[20:24], height)
	out[24] = 8
	out[25] = colorType
	return out
}

func pngChunk(chunkType string, data []byte) []byte {
	out := make([]byte, 8+len(data)+4)
	binary.BigEndian.PutUint32(out[0:4], uint32(len(data)))
	copy(out[4:8], chunkType)
	copy(out[8:8+len(data)], data)
	return out
}

func buildAnimatedPNG() []byte {
	out := pngHeader(100, 80, 6)
	acTL := make([]byte, 8)
	binary.BigEndian.PutUint32(acTL[0:4], 2)
	out = append(out, pngChunk("acTL", acTL)...)
	fcTL := make([]byte, 26)
	binary.BigEndian.PutUint32(fcTL[4:8], 100)
	binary.BigEndian.PutUint32(fcTL[8:12], 80)
	binary.BigEndian.PutUint16(fcTL[20:22], 1)
	binary.BigEndian.PutUint16(fcTL[22:24], 10)
	out = append(out, pngChunk("fcTL", fcTL)...)
	fcTL2 := append([]byte(nil), fcTL...)
	binary.BigEndian.PutUint16(fcTL2[20:22], 3)
	binary.BigEndian.PutUint16(fcTL2[22:24], 20)
	out = append(out, pngChunk("fcTL", fcTL2)...)
	return out
}

func webpChunk(chunkType string, data []byte) []byte {
	out := make([]byte, 8+len(data))
	copy(out[0:4], chunkType)
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(data)))
	copy(out[8:], data)
	if len(data)%2 == 1 {
		out = append(out, 0)
	}
	return out
}

func buildAnimatedWebP() ([]byte, []int64) {
	vp8x := make([]byte, 10)
	vp8x[0] = 0x02 | 0x10
	width := 321
	height := 240
	put3LE(vp8x[4:7], width-1)
	put3LE(vp8x[7:10], height-1)
	anim := make([]byte, 6)
	copy(anim, []byte{0xff, 0xff, 0xff, 0xff, 0, 0})
	body := append(webpChunk("VP8X", vp8x), webpChunk("ANIM", anim)...)
	offsets := make([]int64, 0, 2)
	for index, duration := range []int{100, 200} {
		anmf := make([]byte, 16)
		put3LE(anmf[12:15], duration)
		anmf[15] = byte(index)
		chunkOffset := int64(12 + len(body))
		body = append(body, webpChunk("ANMF", anmf)...)
		offsets = append(offsets, chunkOffset+8+12)
	}
	riff := make([]byte, 0, 12+len(body))
	riff = append(riff, "RIFF"...)
	size := make([]byte, 4)
	binary.LittleEndian.PutUint32(size, uint32(4+len(body)))
	riff = append(riff, size...)
	riff = append(riff, "WEBP"...)
	riff = append(riff, body...)
	return riff, offsets
}

func put3LE(target []byte, value int) {
	target[0] = byte(value)
	target[1] = byte(value >> 8)
	target[2] = byte(value >> 16)
}

func TestReadMediaHeadersGIF(t *testing.T) {
	data := buildGIF(gifFrame(10, true), gifFrame(25, false))
	path := writeTempBytes(t, "animated.gif", data)
	headers, err := ReadMediaHeaders(context.Background(), path)
	if err != nil {
		t.Fatalf("ReadMediaHeaders GIF: %v", err)
	}
	if headers.ImageFormat != "gif" || headers.Width == nil || *headers.Width != 320 || headers.Height == nil || *headers.Height != 240 {
		t.Fatalf("GIF geometry = %+v", headers)
	}
	if headers.Alpha == nil || !*headers.Alpha {
		t.Fatal("GIF alpha flag not detected")
	}
	if headers.Animated == nil || !*headers.Animated || headers.Frames == nil || *headers.Frames != 2 {
		t.Fatalf("GIF animation = %+v", headers)
	}
	if len(headers.FrameDurationsMs) != 2 || headers.FrameDurationsMs[0] != 100 || headers.FrameDurationsMs[1] != 250 {
		t.Fatalf("GIF durations = %v", headers.FrameDurationsMs)
	}
}

func TestReadMediaHeadersGIFInvalid(t *testing.T) {
	badControl := buildGIF()
	badControl = append(badControl[:13], 0x21, 0xf9, 0x05, 0, 0, 0, 0, 0, 0x3b)
	if _, err := ReadMediaHeaders(context.Background(), writeTempBytes(t, "bad.gif", badControl)); err == nil {
		t.Fatal("invalid GIF control block must fail")
	}
	badBlock := append(buildGIF()[:13], 0x99, 0x00)
	if _, err := ReadMediaHeaders(context.Background(), writeTempBytes(t, "bad-block.gif", badBlock)); err == nil {
		t.Fatal("invalid GIF block tag must fail")
	}
}

func TestReadMediaHeadersPNG(t *testing.T) {
	still := pngHeader(640, 480, 6)
	headers, err := ReadMediaHeaders(context.Background(), writeTempBytes(t, "still.png", still))
	if err != nil {
		t.Fatal(err)
	}
	if headers.ImageFormat != "png" || headers.Width == nil || *headers.Width != 640 || headers.Height == nil || *headers.Height != 480 {
		t.Fatalf("PNG geometry = %+v", headers)
	}
	if headers.Alpha == nil || !*headers.Alpha || headers.Animated == nil || *headers.Animated || *headers.Frames != 1 {
		t.Fatalf("PNG facts = %+v", headers)
	}

	animated := buildAnimatedPNG()
	headers, err = ReadMediaHeaders(context.Background(), writeTempBytes(t, "animated.png", animated))
	if err != nil {
		t.Fatal(err)
	}
	if headers.Animated == nil || !*headers.Animated || headers.Frames == nil || *headers.Frames != 2 {
		t.Fatalf("APNG facts = %+v", headers)
	}
	if len(headers.FrameDurationsMs) != 2 {
		t.Fatalf("APNG durations = %v", headers.FrameDurationsMs)
	}
	if headers.FrameDurationsMs[0] != 100 || headers.FrameDurationsMs[1] != 150 {
		t.Fatalf("APNG durations = %v; want 100 and 150", headers.FrameDurationsMs)
	}

	badSignature := pngHeader(10, 10, 2)
	copy(badSignature[12:16], "BAD!")
	if _, err := ReadMediaHeaders(context.Background(), writeTempBytes(t, "bad.png", badSignature)); err == nil {
		t.Fatal("missing PNG IHDR must fail")
	}
	truncated := pngHeader(10, 10, 2)
	badChunk := make([]byte, 12)
	binary.BigEndian.PutUint32(badChunk[0:4], 100)
	copy(badChunk[4:8], "tEXt")
	truncated = append(truncated, badChunk...)
	if _, err := ReadMediaHeaders(context.Background(), writeTempBytes(t, "truncated.png", truncated)); err == nil {
		t.Fatal("truncated PNG chunk must fail")
	}
}

func TestReadMediaHeadersWebPAnimated(t *testing.T) {
	data, offsets := buildAnimatedWebP()
	path := writeTempBytes(t, "animated.webp", data)
	headers, err := ReadMediaHeaders(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if headers.ImageFormat != "webp" || headers.Width == nil || *headers.Width != 321 || headers.Height == nil || *headers.Height != 240 {
		t.Fatalf("WebP geometry = %+v", headers)
	}
	if headers.Alpha == nil || !*headers.Alpha || headers.Animated == nil || !*headers.Animated {
		t.Fatalf("WebP flags = %+v", headers)
	}
	if headers.Frames == nil || *headers.Frames != 2 {
		t.Fatalf("WebP frames = %v", headers.Frames)
	}
	if len(headers.FrameDurationsMs) != 2 || headers.FrameDurationsMs[0] != 100 || headers.FrameDurationsMs[1] != 200 {
		t.Fatalf("WebP durations = %v", headers.FrameDurationsMs)
	}
	if len(headers.WebpDurationOffsets) != 2 || headers.WebpDurationOffsets[0] != offsets[0] || headers.WebpDurationOffsets[1] != offsets[1] {
		t.Fatalf("WebP offsets = %v; want %v", headers.WebpDurationOffsets, offsets)
	}

	truncated := append([]byte(nil), data[:len(data)-5]...)
	if _, err := ReadMediaHeaders(context.Background(), writeTempBytes(t, "truncated.webp", truncated)); err == nil {
		t.Fatal("truncated WebP chunk must fail")
	}
}

func TestReadMediaHeadersBrandsPlaylistAndShortFile(t *testing.T) {
	headers, err := ReadMediaHeaders(context.Background(), writeTempBytes(t, "movie.mov", []byte("\x00\x00\x00\x18ftypqt  \x00\x00\x00\x08")))
	if err != nil {
		t.Fatal(err)
	}
	if headers.ISOBrand != "qt  " {
		t.Fatalf("ISO brand = %q", headers.ISOBrand)
	}

	ebml := append([]byte{0x1a, 0x45, 0xdf, 0xa3}, make([]byte, 8)...)
	ebml = append(ebml, 0x42, 0x82, 0x84, 'w', 'e', 'b', 'm')
	headers, err = ReadMediaHeaders(context.Background(), writeTempBytes(t, "video.webm", ebml))
	if err != nil {
		t.Fatal(err)
	}
	if headers.EBMLType != "webm" {
		t.Fatalf("EBML type = %q", headers.EBMLType)
	}

	matroska := append([]byte{0x1a, 0x45, 0xdf, 0xa3}, make([]byte, 8)...)
	matroska = append(matroska, 0x42, 0x82, 0x88, 'm', 'a', 't', 'r', 'o', 's', 'k', 'a')
	headers, err = ReadMediaHeaders(context.Background(), writeTempBytes(t, "video.mkv", matroska))
	if err != nil {
		t.Fatal(err)
	}
	if headers.EBMLType != "matroska" {
		t.Fatalf("EBML type = %q", headers.EBMLType)
	}

	playlist := append([]byte{0xef, 0xbb, 0xbf}, []byte("#EXTM3U\n#EXTINF:1,\n")...)
	headers, err = ReadMediaHeaders(context.Background(), writeTempBytes(t, "stream.m3u8", playlist))
	if err != nil {
		t.Fatal(err)
	}
	if !headers.Playlist {
		t.Fatal("BOM-prefixed HLS playlist must be detected")
	}

	headers, err = ReadMediaHeaders(context.Background(), writeTempBytes(t, "short.bin", []byte("short")))
	if err != nil || !reflect.DeepEqual(headers, MediaHeaders{}) {
		t.Fatalf("short file headers = %+v, %v; want empty", headers, err)
	}
}

func TestReadMediaHeadersCancellationAndUnicodePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vídeo-🎬.gif")
	if err := os.WriteFile(path, buildGIF(gifFrame(5, false)), 0o600); err != nil {
		t.Fatal(err)
	}
	headers, err := ReadMediaHeaders(context.Background(), path)
	if err != nil || headers.ImageFormat != "gif" {
		t.Fatalf("unicode path read = %+v, %v", headers, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadMediaHeaders(ctx, path); err == nil {
		t.Fatal("canceled header read must fail")
	}
	if bytes.Equal(buildGIF(gifFrame(5, false)), nil) {
		t.Fatal("sanity check failed")
	}
}
