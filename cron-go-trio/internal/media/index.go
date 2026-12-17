package media

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
)

// MoovAtEnd reads at most 64 top-level ISO BMFF boxes to determine whether
// moov follows mdat (true) or precedes mdat (false). Returns nil when the box
// layout is unknown, truncated, invalid, or exceeds the 64-box budget.
func MoovAtEnd(path string) (*bool, error) {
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

	var header [16]byte
	seenMoov := false
	seenMdat := false
	var offset int64

	for count := 0; count < 64 && offset+8 <= size; count++ {
		n, rerr := file.ReadAt(header[:8], offset)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return nil, rerr
		}
		if n != 8 {
			break
		}
		boxType := string(header[4:8])
		rawSize := binary.BigEndian.Uint32(header[0:4])
		headerSize := int64(8)
		var boxSize int64

		switch rawSize {
		case 0:
			boxSize = size - offset
		case 1:
			headerSize = 16
			n2, rerr2 := file.ReadAt(header[8:16], offset+8)
			if rerr2 != nil && !errors.Is(rerr2, io.EOF) {
				return nil, rerr2
			}
			if n2 != 8 {
				return nil, nil
			}
			u := binary.BigEndian.Uint64(header[8:16])
			if u > uint64(size-offset) {
				return nil, nil
			}
			boxSize = int64(u)
		default:
			boxSize = int64(rawSize)
		}

		if boxSize < headerSize || boxSize > size-offset {
			break
		}
		if boxType == "moov" {
			if seenMdat {
				v := true
				return &v, nil
			}
			seenMoov = true
		} else if boxType == "mdat" {
			if seenMoov {
				v := false
				return &v, nil
			}
			seenMdat = true
		}
		offset += boxSize
	}
	return nil, nil
}

// WebMCuesAtFront checks within 64 EBML elements that the Segment places Cues
// before its first Cluster.
func WebMCuesAtFront(path string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return false, err
	}
	size := info.Size()

	var buf [12]byte
	var offset int64
	inSegment := false
	segmentEnd := size
	seenCues := false

	for count := 0; count < 64 && offset+2 <= segmentEnd; count++ {
		toRead := int(min(int64(len(buf)), segmentEnd-offset))
		n, rerr := file.ReadAt(buf[:toRead], offset)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return false, rerr
		}
		if n < 2 {
			break
		}

		idLength := 1
		for idLength <= 4 && (buf[0]&(0x80>>(idLength-1))) == 0 {
			idLength++
		}
		if idLength > 4 || idLength >= n {
			break
		}
		var id uint32
		for i := 0; i < idLength; i++ {
			id = (id << 8) | uint32(buf[i])
		}

		sizeLength := 1
		for sizeLength <= 8 && (buf[idLength]&(0x80>>(sizeLength-1))) == 0 {
			sizeLength++
		}
		if sizeLength > 8 || idLength+sizeLength > n {
			break
		}
		dataSize := uint64(buf[idLength] & (0xff >> sizeLength))
		for i := 1; i < sizeLength; i++ {
			dataSize = (dataSize << 8) | uint64(buf[idLength+i])
		}
		unknownSize := dataSize == (uint64(1)<<(7*sizeLength))-1
		data := offset + int64(idLength+sizeLength)
		if !unknownSize && dataSize > uint64(segmentEnd-data) {
			break
		}

		if id == 0x18538067 && !inSegment {
			inSegment = true
			if !unknownSize {
				segmentEnd = data + int64(dataSize)
			}
			offset = data
			continue
		}
		if inSegment && id == 0x1f43b675 {
			return seenCues, nil
		}
		if inSegment && id == 0x1c53bb6b {
			seenCues = true
		}
		if unknownSize {
			break
		}
		offset = data + int64(dataSize)
	}
	return false, nil
}
