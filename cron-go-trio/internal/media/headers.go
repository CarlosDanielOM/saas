package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

const maxFrameHeaders = 1001

// HeaderFacts holds format, dimension, animation, and container metadata
// extracted directly from file headers without invoking ffprobe.
type HeaderFacts struct {
	Playlist            bool
	ImageFormat         string // "", "gif", "png", "webp"
	Width               int
	Height              int
	Alpha               bool
	Animated            bool
	Frames              *int
	FrameDurationsMs    []float64
	WebPDurationOffsets []int64
	ISOBrand            string
	EBMLType            Container
}

type headerReader struct {
	file  *os.File
	size  int64
	ctx   context.Context
	buf   []byte
	start int64
	end   int64
}

func newHeaderReader(ctx context.Context, file *os.File, size int64) *headerReader {
	return &headerReader{
		file:  file,
		size:  size,
		ctx:   ctx,
		buf:   make([]byte, 64*1024),
		start: -1,
		end:   -1,
	}
}

func (r *headerReader) bytes(offset int64, count int) ([]byte, error) {
	if r.ctx != nil {
		if err := r.ctx.Err(); err != nil {
			return nil, err
		}
	}
	if offset < 0 || count < 0 || count > len(r.buf) || offset+int64(count) > r.size {
		return nil, ErrTruncatedHeader
	}
	if offset < r.start || offset+int64(count) > r.end {
		n, err := r.file.ReadAt(r.buf, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if n < count {
			return nil, ErrTruncatedHeader
		}
		r.start = offset
		r.end = offset + int64(n)
	}
	rel := offset - r.start
	return r.buf[rel : rel+int64(count)], nil
}

func readUint24LE(b []byte) int {
	return int(b[0]) | int(b[1])<<8 | int(b[2])<<16
}

func gifColorTableBytes(flags byte) int64 {
	if flags&0x80 != 0 {
		return 3 * (int64(2) << (flags & 7))
	}
	return 0
}

func gifHeaders(reader *headerReader) (HeaderFacts, error) {
	header, err := reader.bytes(0, 13)
	if err != nil {
		return HeaderFacts{}, err
	}
	width := int(binary.LittleEndian.Uint16(header[6:8]))
	height := int(binary.LittleEndian.Uint16(header[8:10]))
	offset := int64(13) + gifColorTableBytes(header[10])
	delay := 0.0
	alpha := false
	frameDurationsMs := make([]float64, 0)

	for offset < reader.size && len(frameDurationsMs) < maxFrameHeaders {
		tagBuf, err := reader.bytes(offset, 1)
		if err != nil {
			return HeaderFacts{}, err
		}
		offset++
		tag := tagBuf[0]
		if tag == 0x3b {
			break
		}
		if tag == 0x21 {
			labelBuf, err := reader.bytes(offset, 1)
			if err != nil {
				return HeaderFacts{}, err
			}
			offset++
			if labelBuf[0] == 0xf9 {
				control, err := reader.bytes(offset, 5)
				if err != nil {
					return HeaderFacts{}, err
				}
				if control[0] != 4 {
					return HeaderFacts{}, fmt.Errorf("%w: invalid GIF frame control", ErrInvalidHeader)
				}
				delay = float64(binary.LittleEndian.Uint16(control[2:4])) * 10.0
				if (control[1] & 1) != 0 {
					alpha = true
				}
			}
		} else if tag == 0x2c {
			descriptor, err := reader.bytes(offset, 9)
			if err != nil {
				return HeaderFacts{}, err
			}
			// The byte after the optional local color table is the LZW minimum code size.
			offset += 10 + gifColorTableBytes(descriptor[8])
			frameDurationsMs = append(frameDurationsMs, delay)
			delay = 0
		} else {
			return HeaderFacts{}, fmt.Errorf("%w: invalid GIF block", ErrInvalidHeader)
		}

		for {
			lenBuf, err := reader.bytes(offset, 1)
			if err != nil {
				return HeaderFacts{}, err
			}
			offset++
			subLen := int64(lenBuf[0])
			if subLen == 0 {
				break
			}
			offset += subLen
		}
	}

	frames := len(frameDurationsMs)
	return HeaderFacts{
		ImageFormat:      "gif",
		Width:            width,
		Height:           height,
		Alpha:            alpha,
		Frames:           &frames,
		Animated:         frames > 1,
		FrameDurationsMs: frameDurationsMs,
	}, nil
}

func pngHeaders(reader *headerReader) (HeaderFacts, error) {
	header, err := reader.bytes(0, 33)
	if err != nil {
		return HeaderFacts{}, err
	}
	if string(header[12:16]) != "IHDR" {
		return HeaderFacts{}, fmt.Errorf("%w: missing PNG IHDR", ErrInvalidHeader)
	}
	width := int(binary.BigEndian.Uint32(header[16:20]))
	height := int(binary.BigEndian.Uint32(header[20:24]))
	alpha := header[25] == 4 || header[25] == 6
	frames := 1
	frameDurationsMs := make([]float64, 0)

	for offset := int64(33); offset+12 <= reader.size; {
		ch, err := reader.bytes(offset, 8)
		if err != nil {
			return HeaderFacts{}, err
		}
		chunkSize := int64(binary.BigEndian.Uint32(ch[0:4]))
		chunkType := string(ch[4:8])
		if chunkSize > reader.size-offset-12 {
			return HeaderFacts{}, fmt.Errorf("%w: truncated PNG chunk", ErrTruncatedHeader)
		}
		if chunkType == "IEND" || (chunkType == "IDAT" && frames == 1) {
			break
		}
		if chunkType == "acTL" && chunkSize == 8 {
			actl, err := reader.bytes(offset+8, 4)
			if err != nil {
				return HeaderFacts{}, err
			}
			frames = int(binary.BigEndian.Uint32(actl))
			if frames > maxFrameHeaders {
				break
			}
		} else if chunkType == "fcTL" && chunkSize == 26 {
			control, err := reader.bytes(offset+8, 26)
			if err != nil {
				return HeaderFacts{}, err
			}
			num := float64(binary.BigEndian.Uint16(control[20:22]))
			den := float64(binary.BigEndian.Uint16(control[22:24]))
			if den == 0 {
				den = 100
			}
			frameDurationsMs = append(frameDurationsMs, num*1000.0/den)
			if len(frameDurationsMs) >= maxFrameHeaders {
				if len(frameDurationsMs) > frames {
					frames = len(frameDurationsMs)
				}
				break
			}
		} else if chunkType == "tRNS" {
			alpha = true
		}
		offset += chunkSize + 12
	}

	framesCopy := frames
	return HeaderFacts{
		ImageFormat:      "png",
		Width:            width,
		Height:           height,
		Alpha:            alpha,
		Frames:           &framesCopy,
		Animated:         frames > 1,
		FrameDurationsMs: frameDurationsMs,
	}, nil
}

func webpHeaders(reader *headerReader, riffSize int64) (HeaderFacts, error) {
	frames := 1
	facts := HeaderFacts{
		ImageFormat:         "webp",
		Frames:              &frames,
		FrameDurationsMs:    make([]float64, 0),
		WebPDurationOffsets: make([]int64, 0),
	}
	if riffSize > reader.size {
		return HeaderFacts{}, fmt.Errorf("%w: truncated WebP RIFF", ErrTruncatedHeader)
	}
	for offset := int64(12); offset+8 <= riffSize; {
		ch, err := reader.bytes(offset, 8)
		if err != nil {
			return HeaderFacts{}, err
		}
		chunkType := string(ch[0:4])
		chunkSize := int64(binary.LittleEndian.Uint32(ch[4:8]))
		data := offset + 8
		if chunkSize > riffSize-data {
			return HeaderFacts{}, fmt.Errorf("%w: truncated WebP chunk", ErrTruncatedHeader)
		}
		if chunkType == "VP8X" && chunkSize == 10 {
			extended, err := reader.bytes(data, 10)
			if err != nil {
				return HeaderFacts{}, err
			}
			facts.Alpha = (extended[0] & 0x10) != 0
			facts.Animated = (extended[0] & 0x02) != 0
			facts.Width = readUint24LE(extended[4:7]) + 1
			facts.Height = readUint24LE(extended[7:10]) + 1
		} else if chunkType == "ANIM" {
			facts.Animated = true
		} else if chunkType == "ANMF" && chunkSize >= 16 {
			anmf, err := reader.bytes(data, 16)
			if err != nil {
				return HeaderFacts{}, err
			}
			facts.FrameDurationsMs = append(facts.FrameDurationsMs, float64(readUint24LE(anmf[12:15])))
			facts.WebPDurationOffsets = append(facts.WebPDurationOffsets, data+12)
			if len(facts.FrameDurationsMs) >= maxFrameHeaders {
				break
			}
		}
		offset = data + chunkSize + (chunkSize % 2)
	}
	if facts.Animated {
		count := len(facts.FrameDurationsMs)
		facts.Frames = &count
	}
	return facts, nil
}

var (
	pngSignature = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	utf8BOM      = []byte{0xef, 0xbb, 0xbf}
	ebmlWebM     = []byte{0x42, 0x82, 0x80 | 4, 'w', 'e', 'b', 'm'}
	ebmlMatroska = []byte{0x42, 0x82, 0x80 | 8, 'm', 'a', 't', 'r', 'o', 's', 'k', 'a'}
)

// ReadMediaHeaders inspects the local media file header with bounded buffered
// reads to detect playlists, GIF/PNG/APNG/WebP image geometry & animation timing,
// ISO BMFF major brands, and EBML WebM/Matroska document types.
func ReadMediaHeaders(ctx context.Context, path string) (HeaderFacts, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return HeaderFacts{}, err
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return HeaderFacts{}, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return HeaderFacts{}, err
	}
	size := info.Size()
	if size < 12 {
		return HeaderFacts{}, nil
	}

	reader := newHeaderReader(ctx, file, size)
	prefix, err := reader.bytes(0, 12)
	if err != nil {
		return HeaderFacts{}, err
	}

	trimmed := bytes.TrimPrefix(prefix, utf8BOM)
	if bytes.HasPrefix(trimmed, []byte("#EXTM3U")) || bytes.HasPrefix(trimmed, []byte("ffconcat")) {
		return HeaderFacts{Playlist: true}, nil
	}

	sig6 := string(prefix[0:6])
	if sig6 == "GIF87a" || sig6 == "GIF89a" {
		return gifHeaders(reader)
	}
	if bytes.Equal(prefix[0:8], pngSignature) {
		return pngHeaders(reader)
	}
	if string(prefix[0:4]) == "RIFF" && string(prefix[8:12]) == "WEBP" {
		riffSize := int64(binary.LittleEndian.Uint32(prefix[4:8])) + 8
		return webpHeaders(reader, riffSize)
	}
	if string(prefix[4:8]) == "ftyp" {
		return HeaderFacts{ISOBrand: string(prefix[8:12])}, nil
	}
	if binary.BigEndian.Uint32(prefix[0:4]) == 0x1a45dfa3 {
		headerLen := int(min(int64(4096), size))
		ebmlHeader, err := reader.bytes(0, headerLen)
		if err != nil {
			return HeaderFacts{}, err
		}
		if bytes.Contains(ebmlHeader, ebmlWebM) {
			return HeaderFacts{EBMLType: ContainerWebM}, nil
		}
		if bytes.Contains(ebmlHeader, ebmlMatroska) {
			return HeaderFacts{EBMLType: ContainerMatroska}, nil
		}
	}
	return HeaderFacts{}, nil
}
