package doc

import (
	"crypto/rand"
	"encoding/hex"
	"io"
)

// NewUUID returns a random RFC 9562 version 4 UUID in the lowercase form
// of crypto.randomUUID(). It panics only if the system random source fails,
// as crypto.randomUUID would throw.
func NewUUID() string {
	id, err := UUIDFrom(rand.Reader)
	if err != nil {
		panic("doc: random source failed: " + err.Error())
	}
	return id
}

// UUIDFrom builds a version 4 UUID from 16 bytes of source, for tests that
// need deterministic identifiers.
func UUIDFrom(source io.Reader) (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(source, b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], b[10:16])
	return string(out[:]), nil
}

// IsUUID reports whether s is a canonical lowercase or uppercase UUID.
func IsUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch i {
		case 8, 13, 18, 23:
			if s[i] != '-' {
				return false
			}
		default:
			c := s[i]
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return false
			}
		}
	}
	return true
}
