package media

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
)

const (
	maxFrameHeaders  = 1001
	headerBufferSize = 64 * 1024
)

type headerError struct {
	message string
}

func (e *headerError) Error() string { return e.message }

func truncatedHeader() error {
	return &headerError{message: "Truncated media header"}
}

type headerReader struct {
	ctx   context.Context
	file  *os.File
	size  int64
	buf   []byte
	start int64
	end   int64
	valid bool
}

func (r *headerReader) bytes(offset, count int64) ([]byte, error) {
	if cause := contextCause(r.ctx); cause != nil {
		return nil, cause
	}
	if offset < 0 || count > int64(len(r.buf)) || offset+count > r.size {
		return nil, truncatedHeader()
	}
	if !r.valid || offset < r.start || offset+count > r.end {
		n, err := r.file.ReadAt(r.buf, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			if cause := contextCause(r.ctx); cause != nil {
				return nil, cause
			}
			return nil, err
		}
		if int64(n) < count {
			return nil, truncatedHeader()
		}
		r.start = offset
		r.end = offset + int64(n)
		r.valid = true
	}
	return r.buf[offset-r.start : offset-r.start+count], nil
}

func (r *headerReader) byteAt(offset int64) (byte, error) {
	b, err := r.bytes(offset, 1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func readUIntLE(data []byte, offset, count int) int64 {
	var value int64
	for index := count - 1; index >= 0; index-- {
		value = (value << 8) | int64(data[offset+index])
	}
	return value
}

func readUIntBE(data []byte, offset, count int) int64 {
	var value int64
	for index := 0; index < count; index++ {
		value = (value << 8) | int64(data[offset+index])
	}
	return value
}

func gifColorTableBytes(flags byte) int64 {
	if flags&0x80 == 0 {
		return 0
	}
	return 3 * (2 << (flags & 7))
}

func readGIFHeaders(reader *headerReader) (MediaHeaders, error) {
	header, err := reader.bytes(0, 13)
	if err != nil {
		return MediaHeaders{}, err
	}
	width := int(readUIntLE(header, 6, 2))
	height := int(readUIntLE(header, 8, 2))
	offset := int64(13 + gifColorTableBytes(header[10]))
	delay := 0
	alpha := false
	frameDurationsMs := make([]float64, 0)
	for offset < reader.size && len(frameDurationsMs) < maxFrameHeaders {
		tag, err := reader.byteAt(offset)
		if err != nil {
			return MediaHeaders{}, err
		}
		offset++
		if tag == 0x3b {
			break
		}
		if tag == 0x21 {
			label, err := reader.byteAt(offset)
			if err != nil {
				return MediaHeaders{}, err
			}
			offset++
			if label == 0xf9 {
				control, err := reader.bytes(offset, 5)
				if err != nil {
					return MediaHeaders{}, err
				}
				if control[0] != 4 {
					return MediaHeaders{}, &headerError{message: "Invalid GIF frame control"}
				}
				delay = int(readUIntLE(control, 2, 2)) * 10
				alpha = alpha || control[1]&1 != 0
			}
		} else if tag == 0x2c {
			descriptor, err := reader.bytes(offset, 9)
			if err != nil {
				return MediaHeaders{}, err
			}
			offset += 10 + gifColorTableBytes(descriptor[8]) // The byte after the table is the LZW code size.
			frameDurationsMs = append(frameDurationsMs, float64(delay))
			delay = 0
		} else {
			return MediaHeaders{}, &headerError{message: "Invalid GIF block"}
		}
		for {
			length, err := reader.byteAt(offset)
			if err != nil {
				return MediaHeaders{}, err
			}
			offset++
			if length == 0 {
				break
			}
			offset += int64(length)
		}
	}
	return MediaHeaders{
		ImageFormat:         "gif",
		Width:               &width,
		Height:              &height,
		Alpha:               &alpha,
		Frames:              ptrInt(len(frameDurationsMs)),
		Animated:            ptrBool(len(frameDurationsMs) > 1),
		FrameDurationsMs:    frameDurationsMs,
		WebpDurationOffsets: nil,
	}, nil
}

func readPNGHeaders(reader *headerReader) (MediaHeaders, error) {
	header, err := reader.bytes(0, 33)
	if err != nil {
		return MediaHeaders{}, err
	}
	if string(header[12:16]) != "IHDR" {
		return MediaHeaders{}, &headerError{message: "Missing PNG IHDR"}
	}
	width := int(readUIntBE(header, 16, 4))
	height := int(readUIntBE(header, 20, 4))
	alpha := header[25] == 4 || header[25] == 6
	frames := 1
	frameDurationsMs := make([]float64, 0)
	for offset := int64(33); offset+12 <= reader.size; {
		chunkHeader, err := reader.bytes(offset, 8)
		if err != nil {
			return MediaHeaders{}, err
		}
		size := readUIntBE(chunkHeader, 0, 4)
		chunkType := string(chunkHeader[4:8])
		if size > reader.size-offset-12 {
			return MediaHeaders{}, &headerError{message: "Truncated PNG chunk"}
		}
		if chunkType == "IEND" || (chunkType == "IDAT" && frames == 1) {
			break
		}
		if chunkType == "acTL" && size == 8 {
			control, err := reader.bytes(offset+8, 4)
			if err != nil {
				return MediaHeaders{}, err
			}
			frames = int(readUIntBE(control, 0, 4))
			if frames > maxFrameHeaders {
				break
			}
			offset += size + 12
			continue
		}
		if chunkType == "fcTL" && size == 26 {
			control, err := reader.bytes(offset+8, 26)
			if err != nil {
				return MediaHeaders{}, err
			}
			denominator := readUIntBE(control, 22, 2)
			if denominator == 0 {
				denominator = 100
			}
			frameDurationsMs = append(frameDurationsMs, float64(readUIntBE(control, 20, 2))*1000/float64(denominator))
			if len(frameDurationsMs) >= maxFrameHeaders {
				if len(frameDurationsMs) > frames {
					frames = len(frameDurationsMs)
				}
				break
			}
			offset += size + 12
			continue
		}
		if chunkType == "tRNS" {
			alpha = true
		}
		offset += size + 12
	}
	return MediaHeaders{
		ImageFormat:      "png",
		Width:            &width,
		Height:           &height,
		Alpha:            &alpha,
		Frames:           &frames,
		Animated:         ptrBool(frames > 1),
		FrameDurationsMs: frameDurationsMs,
	}, nil
}

func readWebPHeaders(reader *headerReader, riffSize int64) (MediaHeaders, error) {
	facts := MediaHeaders{
		ImageFormat:         "webp",
		Frames:              ptrInt(1),
		FrameDurationsMs:    make([]float64, 0),
		WebpDurationOffsets: make([]int64, 0),
	}
	if riffSize > reader.size {
		return MediaHeaders{}, &headerError{message: "Truncated WebP RIFF"}
	}
	animated := false
	animatedSet := false
	for offset := int64(12); offset+8 <= riffSize; {
		header, err := reader.bytes(offset, 8)
		if err != nil {
			return MediaHeaders{}, err
		}
		chunkType := string(header[0:4])
		size := readUIntLE(header, 4, 4)
		data := offset + 8
		if size > riffSize-data {
			return MediaHeaders{}, &headerError{message: "Truncated WebP chunk"}
		}
		if chunkType == "VP8X" && size == 10 {
			extended, err := reader.bytes(data, 10)
			if err != nil {
				return MediaHeaders{}, err
			}
			alpha := extended[0]&0x10 != 0
			animated = extended[0]&0x02 != 0
			animatedSet = true
			width := int(readUIntLE(extended, 4, 3) + 1)
			height := int(readUIntLE(extended, 7, 3) + 1)
			facts.Alpha = &alpha
			facts.Animated = &animated
			facts.Width = &width
			facts.Height = &height
		} else if chunkType == "ANIM" {
			animated = true
			animatedSet = true
			facts.Animated = ptrBool(true)
		} else if chunkType == "ANMF" && size >= 16 {
			frame, err := reader.bytes(data, 16)
			if err != nil {
				return MediaHeaders{}, err
			}
			facts.FrameDurationsMs = append(facts.FrameDurationsMs, float64(readUIntLE(frame, 12, 3)))
			facts.WebpDurationOffsets = append(facts.WebpDurationOffsets, data+12)
			if len(facts.FrameDurationsMs) >= maxFrameHeaders {
				break
			}
		}
		offset = data + size + (size % 2)
	}
	if animated || (animatedSet && facts.Animated != nil && *facts.Animated) {
		facts.Animated = ptrBool(true)
		facts.Frames = ptrInt(len(facts.FrameDurationsMs))
	}
	return facts, nil
}

// ReadMediaHeaders opens path and reads bounded container headers (GIF, PNG,
// animated PNG, WebP, ISO BMFF brand, EBML DocType). It never decodes frames
// and rejects playlists (after an optional UTF-8 BOM). Header truncation or
// malformed chunks return a descriptive error; I/O and context errors are
// returned unchanged.
func ReadMediaHeaders(ctx context.Context, path string) (MediaHeaders, error) {
	if cause := contextCause(ctx); cause != nil {
		return MediaHeaders{}, cause
	}
	file, err := os.Open(path)
	if err != nil {
		return MediaHeaders{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return MediaHeaders{}, err
	}
	size := info.Size()
	if size < 12 {
		return MediaHeaders{}, nil
	}
	reader := &headerReader{ctx: ctx, file: file, size: size, buf: make([]byte, headerBufferSize)}
	prefix, err := reader.bytes(0, 12)
	if err != nil {
		return MediaHeaders{}, err
	}
	prefixCopy := append([]byte(nil), prefix...)
	text := bytes.TrimPrefix(prefixCopy, []byte{0xef, 0xbb, 0xbf})
	if bytes.HasPrefix(text, []byte("#EXTM3U")) || bytes.HasPrefix(text, []byte("ffconcat")) {
		return MediaHeaders{Playlist: true}, nil
	}
	signature := string(prefixCopy[0:6])
	if signature == "GIF87a" || signature == "GIF89a" {
		return readGIFHeaders(reader)
	}
	if bytes.Equal(prefixCopy[0:8], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}) {
		return readPNGHeaders(reader)
	}
	if string(prefixCopy[0:4]) == "RIFF" && string(prefixCopy[8:12]) == "WEBP" {
		riffSize := readUIntLE(prefixCopy, 4, 4) + 8
		return readWebPHeaders(reader, riffSize)
	}
	if string(prefixCopy[4:8]) == "ftyp" {
		return MediaHeaders{ISOBrand: string(prefixCopy[8:12])}, nil
	}
	if readUIntBE(prefixCopy, 0, 4) == 0x1a45dfa3 {
		headerSize := int64(4096)
		if size < headerSize {
			headerSize = size
		}
		header, err := reader.bytes(0, headerSize)
		if err != nil {
			return MediaHeaders{}, err
		}
		for _, ebmlType := range []string{"webm", "matroska"} {
			marker := append([]byte{0x42, 0x82, byte(0x80 | len(ebmlType))}, []byte(ebmlType)...)
			if bytes.Contains(header, marker) {
				return MediaHeaders{EBMLType: ebmlType}, nil
			}
		}
	}
	return MediaHeaders{}, nil
}

func ptrInt(value int) *int           { return &value }
func ptrBool(value bool) *bool        { return &value }
func ptrFloat(value float64) *float64 { return &value }
