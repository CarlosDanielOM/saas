package media

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func isoBox(boxType string, size uint32, headerSize int) []byte {
	out := make([]byte, headerSize)
	binary.BigEndian.PutUint32(out[0:4], size)
	copy(out[4:8], boxType)
	if headerSize == 16 {
		binary.BigEndian.PutUint64(out[8:16], 16)
	}
	return out
}

func TestMoovAtEnd(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "probe.mp4")
	cases := []struct {
		name  string
		boxes [][]byte
		want  *bool
	}{
		{"ordinary moov after mdat", [][]byte{isoBox("ftyp", 1, 16), isoBox("mdat", 8, 8), isoBox("moov", 8, 8)}, ptrBool(true)},
		{"moov before zero-size mdat", [][]byte{isoBox("moov", 8, 8), isoBox("mdat", 0, 8)}, ptrBool(false)},
		{"mdat beyond EOF invalid", [][]byte{isoBox("moov", 8, 8), isoBox("mdat", 12345, 8)}, nil},
		{"undersized box", [][]byte{isoBox("free", 4, 8), isoBox("mdat", 8, 8), isoBox("moov", 8, 8)}, nil},
		{"zero-size free", [][]byte{isoBox("free", 0, 8), isoBox("mdat", 8, 8), isoBox("moov", 8, 8)}, nil},
		{"more than 64 boxes", func() [][]byte {
			boxes := make([][]byte, 0, 67)
			for index := 0; index < 65; index++ {
				boxes = append(boxes, isoBox("free", 8, 8))
			}
			boxes = append(boxes, isoBox("mdat", 8, 8), isoBox("moov", 8, 8))
			return boxes
		}(), nil},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			data := make([]byte, 0)
			for _, box := range test.boxes {
				data = append(data, box...)
			}
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := MoovAtEnd(context.Background(), path)
			if err != nil {
				t.Fatalf("MoovAtEnd: %v", err)
			}
			if test.want == nil {
				if got != nil {
					t.Fatalf("MoovAtEnd = %v; want nil", *got)
				}
				return
			}
			if got == nil || *got != *test.want {
				t.Fatalf("MoovAtEnd = %v; want %v", got, *test.want)
			}
		})
	}
	if _, err := MoovAtEnd(context.Background(), filepath.Join(directory, "missing.mp4")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := MoovAtEnd(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled MoovAtEnd error = %v", err)
	}
}

func ebmlHeader(id uint32, idLen int, sizeByte byte, data ...byte) []byte {
	out := make([]byte, 0, idLen+1+len(data))
	for shift := (idLen - 1) * 8; shift >= 0; shift -= 8 {
		out = append(out, byte(id>>shift))
	}
	out = append(out, sizeByte)
	return append(out, data...)
}

func TestWebMCuesAtFront(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "video.webm")
	segmentID := []byte{0x18, 0x53, 0x80, 0x67}
	cues := []byte{0x1c, 0x53, 0xbb, 0x6b, 0x80}
	cluster := []byte{0x1f, 0x43, 0xb6, 0x75, 0x80}

	knownSegment := func(content ...[]byte) []byte {
		body := make([]byte, 0)
		for _, part := range content {
			body = append(body, part...)
		}
		out := append([]byte(nil), segmentID...)
		out = append(out, byte(0x80|len(body)))
		return append(out, body...)
	}
	unknownSegment := func(content ...[]byte) []byte {
		out := append([]byte(nil), segmentID...)
		out = append(out, 0xff)
		for _, part := range content {
			out = append(out, part...)
		}
		return out
	}
	header := ebmlHeader(0x1a45dfa3, 4, 0x80)
	cases := []struct {
		name string
		data []byte
		want bool
	}{
		{"cues before cluster", append(header, knownSegment(cues, cluster)...), true},
		{"cues after cluster", append(header, knownSegment(cluster, cues)...), false},
		{"no cues", append(header, knownSegment(cluster)...), false},
		{"unknown segment size", append(header, unknownSegment(cues, cluster)...), true},
		{"empty file", nil, false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(path, test.data, 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := WebMCuesAtFront(context.Background(), path)
			if err != nil {
				t.Fatalf("WebMCuesAtFront: %v", err)
			}
			if got != test.want {
				t.Fatalf("WebMCuesAtFront = %v; want %v", got, test.want)
			}
		})
	}
	if _, err := WebMCuesAtFront(context.Background(), filepath.Join(directory, "missing.webm")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file error = %v", err)
	}
}
