package media

import (
	"context"
	"errors"
	"io"
	"os"
)

// WebMCuesAtFront reports whether the WebM muxer placed Cues inside the
// Segment before the first Cluster. It inspects at most 64 EBML elements and
// never decodes media data.
func WebMCuesAtFront(ctx context.Context, path string) (bool, error) {
	if cause := contextCause(ctx); cause != nil {
		return false, cause
	}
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
	buffer := make([]byte, 12)
	var offset int64
	inSegment := false
	segmentEnd := size
	seenCues := false
	for count := 0; count < 64 && offset+2 <= segmentEnd; count++ {
		if cause := contextCause(ctx); cause != nil {
			return false, cause
		}
		toRead := int64(len(buffer))
		if segmentEnd-offset < toRead {
			toRead = segmentEnd - offset
		}
		n, readErr := file.ReadAt(buffer[:toRead], offset)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return false, readErr
		}
		bytesRead := int64(n)
		idLength := 1
		for idLength <= 4 && buffer[0]&byte(0x80>>(idLength-1)) == 0 {
			idLength++
		}
		if idLength > 4 || int64(idLength) >= bytesRead {
			break
		}
		id := uint64(readUIntBE(buffer[:idLength], 0, idLength))
		length := 1
		for length <= 8 && buffer[idLength]&byte(0x80>>(length-1)) == 0 {
			length++
		}
		if length > 8 || idLength+length > int(bytesRead) {
			break
		}
		dataSize := uint64(buffer[idLength] & byte(0xff>>uint(length)))
		for index := 1; index < length; index++ {
			dataSize = (dataSize << 8) | uint64(buffer[idLength+index])
		}
		unknownSize := dataSize == (uint64(1)<<uint(7*length))-1
		data := offset + int64(idLength+length)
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
