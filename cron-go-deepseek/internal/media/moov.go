package media

import (
	"context"
	"errors"
	"io"
	"os"
)

// MoovAtEnd reads the top-level ISO BMFF boxes and reports whether moov comes
// after mdat. A nil result means the index order is unknown (distinct from a
// confirmed front index returned as *false).
func MoovAtEnd(ctx context.Context, path string) (*bool, error) {
	if cause := contextCause(ctx); cause != nil {
		return nil, cause
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	header := make([]byte, 16)
	seenMoov := false
	seenMdat := false
	var offset int64
	for count := 0; count < 64 && offset+8 <= size; count++ {
		if cause := contextCause(ctx); cause != nil {
			return nil, cause
		}
		n, err := file.ReadAt(header[:8], offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if n != 8 {
			break
		}
		boxType := string(header[4:8])
		boxSize := readUIntBE(header, 0, 4)
		headerSize := int64(8)
		if boxSize == 1 {
			headerSize = 16
		}
		if boxSize == 0 {
			boxSize = size - offset
		}
		if boxSize == 1 {
			n, err := file.ReadAt(header[8:16], offset+8)
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, err
			}
			if n != 8 {
				break
			}
			large := uint64(readUIntBE(header, 8, 8))
			const maxSafeInteger = uint64(9007199254740991)
			if large > maxSafeInteger {
				break
			}
			boxSize = int64(large)
		}
		if boxSize < headerSize || boxSize > size-offset {
			break
		}
		if boxType == "moov" {
			if seenMdat {
				value := true
				return &value, nil
			}
			seenMoov = true
		} else if boxType == "mdat" {
			if seenMoov {
				value := false
				return &value, nil
			}
			seenMdat = true
		}
		offset += boxSize
	}
	return nil, nil
}
