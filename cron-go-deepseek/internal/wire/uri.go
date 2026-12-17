package wire

import "strings"

// EncodeURIComponent matches JavaScript's encodeURIComponent over UTF-8 bytes:
// unreserved characters stay literal and every reserved or non-ASCII byte is
// percent-encoded with uppercase hex digits.
func EncodeURIComponent(value string) string {
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	out.Grow(len(value))
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			strings.IndexByte("-_.!~*'()", c) >= 0 {
			out.WriteByte(c)
			continue
		}
		out.WriteByte('%')
		out.WriteByte(hex[c>>4])
		out.WriteByte(hex[c&0x0f])
	}
	return out.String()
}
